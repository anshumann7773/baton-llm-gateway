package server

import (
	"encoding/json"
	"fmt"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// anthropicFormat writes messages.
type anthropicFormat struct {
	block  int  // the index of the current content block
	inText bool // a text block is open
}

type fields map[string]any

func event(name string, f fields) string {
	f["type"] = name
	raw, _ := json.Marshal(f)
	return fmt.Sprintf("event: %s\ndata: %s\n\n", name, raw)
}

func anthropicUsage(u chat.Usage) fields {
	return fields{"input_tokens": u.Input, "cache_read_input_tokens": u.CacheRead,
		"cache_creation_input_tokens": u.CacheWrite + u.CacheWriteLong, "output_tokens": u.Output}
}

func (f *anthropicFormat) begin(id, model string) string {
	return event("message_start", fields{"message": fields{"id": "msg_" + id, "type": "message", "role": "assistant",
		"model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": anthropicUsage(chat.Usage{})}})
}

func (f *anthropicFormat) start(block any) string {
	return event("content_block_start", fields{"index": f.block, "content_block": block})
}

func (f *anthropicFormat) delta(delta fields) string {
	return event("content_block_delta", fields{"index": f.block, "delta": delta})
}

func (f *anthropicFormat) stop() string {
	f.block++
	return event("content_block_stop", fields{"index": f.block - 1})
}

func (f *anthropicFormat) closeText() string {
	if !f.inText {
		return ""
	}
	f.inText = false
	return f.stop()
}

func (f *anthropicFormat) event(e chat.Event) string {
	if e.Text != "" {
		lines := ""
		if !f.inText {
			f.inText = true
			lines = f.start(fields{"type": "text", "text": ""})
		}
		return lines + f.delta(fields{"type": "text_delta", "text": e.Text})
	}
	lines := f.closeText()
	switch {
	case e.ToolCall != nil:
		c := e.ToolCall
		return lines + f.start(fields{"type": "tool_use", "id": c.ID, "name": c.Name, "input": fields{}}) +
			f.delta(fields{"type": "input_json_delta", "partial_json": c.Arguments}) + f.stop()
	case e.Thinking != nil:
		var block struct {
			Type      string `json:"type"`
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
		}
		json.Unmarshal(e.Thinking.Raw, &block)
		if block.Type != "thinking" {
			return lines + f.start(e.Thinking.Raw) + f.stop()
		}
		return lines + f.start(fields{"type": "thinking", "thinking": "", "signature": ""}) +
			f.delta(fields{"type": "thinking_delta", "thinking": block.Thinking}) +
			f.delta(fields{"type": "signature_delta", "signature": block.Signature}) + f.stop()
	}
	return lines
}

func anthropicStopReason(finish chat.Finish) string {
	switch finish {
	case chat.Length:
		return "max_tokens"
	case chat.ToolCalls:
		return "tool_use"
	case chat.Refused:
		return "refusal"
	}
	return "end_turn"
}

func (f *anthropicFormat) end(finish chat.Finish, usage chat.Usage) string {
	return f.closeText() +
		event("message_delta", fields{"delta": fields{"stop_reason": anthropicStopReason(finish), "stop_sequence": nil},
			"usage": anthropicUsage(usage)}) +
		event("message_stop", fields{})
}

func (f *anthropicFormat) ping() string { return event("ping", fields{}) }

func (f *anthropicFormat) broken(p problem) string {
	return event("error", fields{"error": fields{"type": p.code, "message": p.message}})
}

func (f *anthropicFormat) problem(p problem) any {
	return fields{"type": "error", "error": fields{"type": p.code, "message": p.message}}
}

func (f *anthropicFormat) whole(id, model string, events []chat.Event, finish chat.Finish, usage chat.Usage) any {
	content, text := []any{}, ""
	closeText := func() {
		if text != "" {
			content = append(content, fields{"type": "text", "text": text})
			text = ""
		}
	}
	for _, e := range events {
		text += e.Text
		switch {
		case e.ToolCall != nil:
			closeText()
			input := json.RawMessage(e.ToolCall.Arguments)
			if !json.Valid(input) {
				input = json.RawMessage("{}")
			}
			content = append(content, fields{"type": "tool_use", "id": e.ToolCall.ID, "name": e.ToolCall.Name, "input": input})
		case e.Thinking != nil:
			closeText()
			content = append(content, e.Thinking.Raw)
		}
	}
	closeText()
	return fields{"id": "msg_" + id, "type": "message", "role": "assistant", "model": model, "content": content,
		"stop_reason": anthropicStopReason(finish), "stop_sequence": nil, "usage": anthropicUsage(usage)}
}
