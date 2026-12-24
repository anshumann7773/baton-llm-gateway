package provider

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// anthropic speaks the Messages API.
type anthropic struct{ api }

var errNoEnd = errors.New("the stream ended before the answer did")

type anthropicUsage struct {
	InputTokens              *int `json:"input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheCreation            struct {
		Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

type anthropicEvent struct {
	Type    string `json:"type"`
	Message struct {
		Usage anthropicUsage `json:"usage"`
	} `json:"message"`
	ContentBlock json.RawMessage `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage anthropicUsage `json:"usage"`
}

func (p anthropic) Stream(ctx context.Context, model Model, req *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		header := http.Header{}
		header.Set("X-Api-Key", p.key)
		header.Set("Anthropic-Version", "2023-06-01")
		body, err := p.post(ctx, "/messages", header, anthropicBody(model, req))
		if err != nil {
			yield(chat.Event{}, err)
			return
		}
		defer body.Close()

		var usage chat.Usage
		var finish chat.Finish
		var block openBlock
		for data, err := range serverSentEvents(ctx, body) {
			if err != nil {
				yield(chat.Event{}, err)
				return
			}
			var event anthropicEvent
			if err := json.Unmarshal(data, &event); err != nil {
				yield(chat.Event{}, &Error{Kind: CutOff, Message: "unreadable data in the stream"})
				return
			}
			var out chat.Event
			switch event.Type {
			case "error":
				yield(chat.Event{}, streamError(data))
				return
			case "message_start":
				event.Message.Usage.addTo(&usage)
				out.Usage = &usage
			case "content_block_start":
				out = block.start(event.ContentBlock)
			case "content_block_delta":
				out = block.add(event)
			case "content_block_stop":
				out = block.finish()
			case "message_delta":
				event.Usage.addTo(&usage)
				out.Usage = &usage
				if event.Delta.StopReason != "" {
					finish = anthropicFinish(event.Delta.StopReason)
				}
			case "message_stop":
				if finish != "" {
					yield(chat.Event{Finish: finish}, nil)
					return
				}
			default: // pings, and events added to the API later
				out.Working = true
			}
			if out != (chat.Event{}) && !yield(out, nil) {
				return
			}
		}
		yield(chat.Event{}, broken(ctx, CutOff, errNoEnd))
	}
}

// addTo overwrites the counts that are present: they are totals, not additions.
func (u anthropicUsage) addTo(total *chat.Usage) {
	set := func(to *int, from *int) {
		if from != nil {
			*to = *from
		}
	}
	set(&total.Input, u.InputTokens)
	set(&total.CacheRead, u.CacheReadInputTokens)
	set(&total.Output, u.OutputTokens)
	if u.CacheCreationInputTokens != nil {
		if u.CacheCreation.Ephemeral1h > 0 {
			total.CacheWriteLong = u.CacheCreation.Ephemeral1h
		}
		total.CacheWrite = *u.CacheCreationInputTokens - total.CacheWriteLong
	}
	*total = total.Plausible()
}

func anthropicFinish(reason string) chat.Finish {
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return chat.Length
	case "tool_use":
		return chat.ToolCalls
	case "refusal":
		return chat.Refused
	}
	return chat.Stop
}

// openBlock collects a content block while it streams in.
type openBlock struct {
	kind      string
	fields    map[string]any
	arguments string
	thinking  string
	signature string
}

func (b *openBlock) start(raw json.RawMessage) chat.Event {
	*b = openBlock{}
	json.Unmarshal(raw, &b.fields)
	b.kind, _ = b.fields["type"].(string)
	if text, _ := b.fields["text"].(string); b.kind == "text" && text != "" {
		return chat.Event{Text: text}
	}
	return chat.Event{Working: true}
}

func (b *openBlock) add(event anthropicEvent) chat.Event {
	b.arguments += event.Delta.PartialJSON
	b.thinking += event.Delta.Thinking
	b.signature += event.Delta.Signature
	if event.Delta.Text != "" {
		return chat.Event{Text: event.Delta.Text}
	}
	return chat.Event{Working: true}
}

func (b *openBlock) finish() chat.Event {
	switch b.kind {
	case "tool_use":
		if b.arguments == "" {
			b.arguments = "{}"
		}
		id, _ := b.fields["id"].(string)
		name, _ := b.fields["name"].(string)
		return chat.Event{ToolCall: &chat.ToolCall{ID: id, Name: name, Arguments: b.arguments}}
	case "thinking":
		b.fields["thinking"] = b.thinking
		b.fields["signature"] = b.signature
		fallthrough
	case "redacted_thinking":
		raw, _ := json.Marshal(b.fields)
		return chat.Event{Thinking: &chat.Thinking{Raw: raw}}
	}
	return chat.Event{Working: true}
}

func anthropicBody(model Model, req *chat.Request) map[string]any {
	body := sameFormat(req, chat.Anthropic, model)
	body["model"] = model.Name
	body["max_tokens"] = req.MaxTokens
	body["stream"] = true
	addSampling(body, req, model)
	if len(req.Stop) > 0 {
		body["stop_sequences"] = req.Stop
	}
	messages := req.Messages
	var system []any
	for len(messages) > 1 && messages[0].Role == chat.System {
		system = append(system, anthropicBlocks(messages[0], req.Format)...)
		messages = messages[1:]
	}
	if len(system) > 0 {
		body["system"] = system
	}
	var out []any
	for _, m := range messages {
		if blocks := anthropicBlocks(m, req.Format); len(blocks) > 0 {
			out = append(out, map[string]any{"role": m.Role, "content": blocks})
		}
	}
	body["messages"] = out

	var tools []any
	for _, t := range req.Tools {
		if t.Raw != nil {
			tools = append(tools, t.Raw)
			continue
		}
		schema := t.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		tool := map[string]any{"name": t.Name, "input_schema": schema}
		if t.Description != "" {
			tool["description"] = t.Description
		}
		if t.Strict {
			tool["strict"] = true
		}
		if t.CacheControl != nil {
			tool["cache_control"] = t.CacheControl
		}
		tools = append(tools, tool)
	}
	if len(tools) > 0 {
		body["tools"] = tools
		if c := req.ToolChoice; c.Mode != "" || c.NoParallel {
			body["tool_choice"] = anthropicToolChoice(c)
		}
	}
	if s := req.Schema; s != nil && s.Definition != nil {
		body["output_config"] = map[string]any{"format": map[string]any{"type": "json_schema", "schema": s.Definition}}
	}
	return body
}

func anthropicToolChoice(c chat.ToolChoice) map[string]any {
	choice := map[string]any{"type": c.Mode}
	switch c.Mode {
	case "":
		choice["type"] = "auto"
	case "required":
		choice["type"] = "any"
	case "tool":
		choice["name"] = c.Name
	}
	if c.NoParallel {
		choice["disable_parallel_tool_use"] = true
	}
	return choice
}

func anthropicBlocks(m chat.Message, format chat.Format) []any {
	var blocks []any
	for _, part := range m.Parts {
		var block map[string]any
		switch {
		case part.Image != nil:
			block = anthropicImage(*part.Image)
		case part.ToolCall != nil:
			c := part.ToolCall
			input := json.RawMessage(c.Arguments)
			if !json.Valid(input) {
				input = json.RawMessage("{}")
			}
			block = map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input}
		case part.ToolResult != nil:
			r := part.ToolResult
			var content []any
			if r.Text != "" {
				content = append(content, map[string]any{"type": "text", "text": r.Text})
			}
			for _, image := range r.Images {
				content = append(content, anthropicImage(image))
			}
			block = map[string]any{"type": "tool_result", "tool_use_id": r.ID, "content": content}
			if r.IsError {
				block["is_error"] = true
			}
		case part.Thinking != nil:
			blocks = append(blocks, part.Thinking.Raw)
			continue
		case part.Text != "":
			block = map[string]any{"type": "text", "text": part.Text}
		default:
			continue
		}
		if part.CacheControl != nil {
			block["cache_control"] = part.CacheControl
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func anthropicImage(image chat.Image) map[string]any {
	if image.Data == "" {
		return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": image.URL}}
	}
	return map[string]any{"type": "image",
		"source": map[string]any{"type": "base64", "media_type": image.MediaType, "data": image.Data}}
}
