package chat

import (
	"encoding/json"
	"fmt"
	"strings"
)

// openAIRequest holds the fields of a chat completion the gateway understands.
type openAIRequest struct {
	Model               string          `json:"model"`
	Messages            []openAIMessage `json:"messages"`
	Stream              bool            `json:"stream"`
	StreamOptions       *streamOptions  `json:"stream_options"`
	MaxTokens           int             `json:"max_tokens"`
	MaxCompletionTokens int             `json:"max_completion_tokens"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	N                   *int            `json:"n"`
	Stop                json.RawMessage `json:"stop"`
	Tools               []openAITool    `json:"tools"`
	ToolChoice          json.RawMessage `json:"tool_choice"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls"`
	ResponseFormat      *struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string          `json:"name"`
			Schema json.RawMessage `json:"schema"`
			Strict bool            `json:"strict"`
		} `json:"json_schema"`
	} `json:"response_format"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type openAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Strict      bool            `json:"strict"`
	} `json:"function"`
}

var openAIKnown = []string{"model", "messages", "stream", "stream_options", "max_tokens",
	"max_completion_tokens", "temperature", "top_p", "n", "stop", "tools", "tool_choice",
	"parallel_tool_calls", "response_format"}

// StreamWish is how the client wants the answer delivered.
type StreamWish struct {
	Stream bool
	Usage  bool // send the token counts at the end of the stream
}

// ParseOpenAI reads the body of POST /v1/chat/completions.
func ParseOpenAI(body []byte) (*Request, StreamWish, error) {
	var in openAIRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, StreamWish{}, fmt.Errorf("the body is not a valid chat completion request: %w", err)
	}
	if in.N != nil && *in.N != 1 {
		return nil, StreamWish{}, fmt.Errorf("n must be 1")
	}
	if in.MaxTokens < 0 || in.MaxCompletionTokens < 0 {
		return nil, StreamWish{}, errTooFew
	}
	out := &Request{
		Route:     in.Model,
		MaxTokens: max(in.MaxTokens, in.MaxCompletionTokens),
		Sampling:  Sampling{Temperature: in.Temperature, TopP: in.TopP},
		Format:    OpenAI,
		Extra:     unknownFields(body, openAIKnown),
	}
	for i, m := range in.Messages {
		message, err := m.convert()
		if err != nil {
			return nil, StreamWish{}, fmt.Errorf("messages[%d]: %w", i, err)
		}
		out.Messages = appendMessage(out.Messages, message)
	}
	for _, t := range in.Tools {
		if t.Type != "function" {
			return nil, StreamWish{}, fmt.Errorf("tools of type %q are not supported", t.Type)
		}
		f := t.Function
		out.Tools = append(out.Tools, Tool{Name: f.Name, Description: f.Description, Parameters: f.Parameters, Strict: f.Strict})
	}
	var err error
	if out.ToolChoice, err = openAIToolChoice(in.ToolChoice); err != nil {
		return nil, StreamWish{}, err
	}
	out.ToolChoice.NoParallel = in.ParallelToolCalls != nil && !*in.ParallelToolCalls
	if out.Stop, err = oneOrMany(in.Stop); err != nil {
		return nil, StreamWish{}, fmt.Errorf("stop: %w", err)
	}
	if f := in.ResponseFormat; f != nil && f.Type != "text" {
		out.Schema = &Schema{Name: f.JSONSchema.Name, Definition: f.JSONSchema.Schema, Strict: f.JSONSchema.Strict}
	}
	wish := StreamWish{Stream: in.Stream, Usage: in.StreamOptions != nil && in.StreamOptions.IncludeUsage}
	return out, wish, out.check()
}

func (m openAIMessage) convert() (Message, error) {
	parts, err := openAIContent(m.Content)
	if err != nil {
		return Message{}, err
	}
	switch m.Role {
	case "system", "developer":
		return Message{Role: System, Parts: parts}, nil
	case "user":
		return Message{Role: User, Parts: parts}, nil
	case "assistant":
		for _, c := range m.ToolCalls {
			parts = append(parts, Part{ToolCall: &ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: c.Function.Arguments}})
		}
		return Message{Role: Assistant, Parts: parts}, nil
	case "tool":
		result := &ToolResult{ID: m.ToolCallID}
		for _, p := range parts {
			result.Text += p.Text
			if p.Image != nil {
				result.Images = append(result.Images, *p.Image)
			}
		}
		return Message{Role: User, Parts: []Part{{ToolResult: result}}}, nil
	}
	return Message{}, fmt.Errorf("unknown role %q", m.Role)
}

func openAIContent(raw json.RawMessage) ([]Part, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text == "" {
			return nil, nil
		}
		return []Part{{Text: text}}, nil
	}
	var pieces []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Refusal  string `json:"refusal"`
		ImageURL struct {
			URL    string `json:"url"`
			Detail string `json:"detail"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw, &pieces); err != nil {
		return nil, fmt.Errorf("content must be a text or a list of parts")
	}
	var parts []Part
	for _, p := range pieces {
		switch p.Type {
		case "text":
			parts = append(parts, Part{Text: p.Text})
		case "refusal":
			parts = append(parts, Part{Text: p.Refusal})
		case "image_url":
			image := parseImageURL(p.ImageURL.URL)
			image.Detail = p.ImageURL.Detail
			parts = append(parts, Part{Image: image})
		default:
			return nil, fmt.Errorf("content of type %q is not supported", p.Type)
		}
	}
	return parts, nil
}

// parseImageURL takes apart a data: link. Any other link stays a link.
func parseImageURL(url string) *Image {
	head, data, found := strings.Cut(url, ";base64,")
	if media, ok := strings.CutPrefix(head, "data:"); ok && found {
		return &Image{MediaType: media, Data: data}
	}
	return &Image{URL: url}
}

func openAIToolChoice(raw json.RawMessage) (ToolChoice, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return ToolChoice{}, nil
	}
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		if mode != "auto" && mode != "none" && mode != "required" {
			return ToolChoice{}, fmt.Errorf("tool_choice can't be %q", mode)
		}
		return ToolChoice{Mode: mode}, nil
	}
	var named struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &named); err != nil || named.Function.Name == "" {
		return ToolChoice{}, fmt.Errorf("tool_choice is not understood")
	}
	return ToolChoice{Mode: "tool", Name: named.Function.Name}, nil
}
