package chat

import (
	"encoding/json"
	"fmt"
)

// anthropicRequest holds the fields of a message request the gateway understands.
type anthropicRequest struct {
	Model    string          `json:"model"`
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Stream        bool              `json:"stream"`
	MaxTokens     int               `json:"max_tokens"`
	Temperature   *float64          `json:"temperature"`
	TopP          *float64          `json:"top_p"`
	StopSequences []string          `json:"stop_sequences"`
	Tools         []json.RawMessage `json:"tools"`
	ToolChoice    *struct {
		Type                   string `json:"type"`
		Name                   string `json:"name"`
		DisableParallelToolUse bool   `json:"disable_parallel_tool_use"`
	} `json:"tool_choice"`
}

var anthropicKnown = []string{"model", "system", "messages", "stream", "max_tokens",
	"temperature", "top_p", "stop_sequences", "tools", "tool_choice"}

type anthropicBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text"`
	CacheControl json.RawMessage `json:"cache_control"`
	Source       struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	} `json:"source"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// ParseAnthropic reads the body of POST /v1/messages.
func ParseAnthropic(body []byte) (*Request, StreamWish, error) {
	var in anthropicRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, StreamWish{}, fmt.Errorf("the body is not a valid message request: %w", err)
	}
	out := &Request{
		Route:     in.Model,
		MaxTokens: in.MaxTokens,
		Sampling:  Sampling{Temperature: in.Temperature, TopP: in.TopP},
		Stop:      in.StopSequences,
		Format:    Anthropic,
		Extra:     unknownFields(body, anthropicKnown),
	}
	system, err := anthropicContent(in.System)
	if err != nil {
		return nil, StreamWish{}, fmt.Errorf("system: %w", err)
	}
	if len(system) > 0 {
		out.Messages = append(out.Messages, Message{Role: System, Parts: system})
	}
	for i, m := range in.Messages {
		role := Role(m.Role)
		if role != System && role != User && role != Assistant {
			return nil, StreamWish{}, fmt.Errorf("messages[%d]: unknown role %q", i, m.Role)
		}
		parts, err := anthropicContent(m.Content)
		if err != nil {
			return nil, StreamWish{}, fmt.Errorf("messages[%d]: %w", i, err)
		}
		out.Messages = appendMessage(out.Messages, Message{Role: role, Parts: parts})
	}
	for _, raw := range in.Tools {
		var t struct {
			Type         string          `json:"type"`
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			InputSchema  json.RawMessage `json:"input_schema"`
			Strict       bool            `json:"strict"`
			CacheControl json.RawMessage `json:"cache_control"`
		}
		if err := json.Unmarshal(raw, &t); err != nil {
			return nil, StreamWish{}, fmt.Errorf("tools: %w", err)
		}
		tool := Tool{Name: t.Name, Description: t.Description, Parameters: t.InputSchema, Strict: t.Strict, CacheControl: t.CacheControl}
		if t.Type != "" && t.Type != "custom" {
			tool.Raw = raw
		}
		out.Tools = append(out.Tools, tool)
	}
	if c := in.ToolChoice; c != nil {
		mode := c.Type
		switch mode {
		case "auto", "none", "tool":
		case "any":
			mode = "required"
		default:
			return nil, StreamWish{}, fmt.Errorf("tool_choice of type %q is not supported", mode)
		}
		out.ToolChoice = ToolChoice{Mode: mode, Name: c.Name, NoParallel: c.DisableParallelToolUse}
	}
	return out, StreamWish{Stream: in.Stream, Usage: true}, out.check()
}

func anthropicContent(raw json.RawMessage) ([]Part, error) {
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
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, fmt.Errorf("content must be a text or a list of blocks")
	}
	var parts []Part
	for _, rawBlock := range blocks {
		var b anthropicBlock
		if err := json.Unmarshal(rawBlock, &b); err != nil {
			return nil, fmt.Errorf("a content block is not understood: %w", err)
		}
		part := Part{CacheControl: b.CacheControl}
		switch b.Type {
		case "text":
			part.Text = b.Text
		case "image":
			part.Image = &Image{URL: b.Source.URL, MediaType: b.Source.MediaType, Data: b.Source.Data}
		case "tool_use":
			part.ToolCall = &ToolCall{ID: b.ID, Name: b.Name, Arguments: string(b.Input)}
		case "tool_result":
			inner, err := anthropicContent(b.Content)
			if err != nil {
				return nil, err
			}
			result := &ToolResult{ID: b.ToolUseID, IsError: b.IsError}
			for _, p := range inner {
				result.Text += p.Text
				if p.Image != nil {
					result.Images = append(result.Images, *p.Image)
				}
			}
			part.ToolResult = result
		case "thinking", "redacted_thinking":
			part.Thinking = &Thinking{Raw: rawBlock}
		default:
			return nil, fmt.Errorf("content of type %q is not supported", b.Type)
		}
		parts = append(parts, part)
	}
	return parts, nil
}
