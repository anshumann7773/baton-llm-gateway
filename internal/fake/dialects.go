package fake

import (
	"encoding/json"
	"fmt"
)

// dialect writes an answer the way one of the real APIs does.
type dialect interface {
	contentType() string
	begin(model string, input int) string
	piece(text string) string
	toolPiece(i int, name, arguments string) string
	complaint() string
	end(input, output int, finish string) string
	whole(model, text string, input, output int, finish string) any
}

func object(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

type openAI struct{ model string }

func (*openAI) contentType() string { return "text/event-stream" }

func (d *openAI) chunk(delta map[string]any, finish any) string {
	return "data: " + object(map[string]any{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": d.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}) + "\n\n"
}

func (d *openAI) begin(model string, _ int) string {
	d.model = model
	return d.chunk(map[string]any{"role": "assistant", "content": ""}, nil)
}

func (d *openAI) piece(text string) string { return d.chunk(map[string]any{"content": text}, nil) }

func (d *openAI) toolPiece(i int, name, arguments string) string {
	call := map[string]any{"index": 0, "function": map[string]any{"arguments": arguments}}
	if i == 0 {
		call["id"], call["type"] = "call_fake", "function"
		call["function"] = map[string]any{"name": name, "arguments": arguments}
	}
	return d.chunk(map[string]any{"tool_calls": []any{call}}, nil)
}

func (*openAI) complaint() string {
	return `data: {"error":{"type":"server_error","message":"something went wrong"}}` + "\n\n"
}

func openAIUsage(input, output int) map[string]any {
	return map[string]any{"prompt_tokens": input, "completion_tokens": output, "total_tokens": input + output}
}

func (d *openAI) end(input, output int, finish string) string {
	if finish == "tool" {
		finish = "tool_calls"
	}
	usage := object(map[string]any{"object": "chat.completion.chunk", "choices": []any{}, "usage": openAIUsage(input, output)})
	return d.chunk(map[string]any{}, finish) + "data: " + usage + "\n\ndata: [DONE]\n\n"
}

func (*openAI) whole(model, text string, input, output int, finish string) any {
	return map[string]any{"id": "chatcmpl-fake", "object": "chat.completion", "model": model, "usage": openAIUsage(input, output),
		"choices": []any{map[string]any{"index": 0, "finish_reason": finish,
			"message": map[string]any{"role": "assistant", "content": text}}}}
}

type anthropic struct{ started bool }

func (*anthropic) contentType() string { return "text/event-stream" }

func (*anthropic) event(name string, fields map[string]any) string {
	fields["type"] = name
	return fmt.Sprintf("event: %s\ndata: %s\n\n", name, object(fields))
}

func (d *anthropic) begin(model string, input int) string {
	return d.event("message_start", map[string]any{"message": map[string]any{"id": "msg_fake", "type": "message",
		"role": "assistant", "model": model, "content": []any{}, "usage": map[string]any{"input_tokens": input, "output_tokens": 1}}}) +
		d.event("ping", map[string]any{})
}

func (d *anthropic) open(block map[string]any) string {
	if d.started {
		return ""
	}
	d.started = true
	return d.event("content_block_start", map[string]any{"index": 0, "content_block": block})
}

func (d *anthropic) piece(text string) string {
	return d.open(map[string]any{"type": "text", "text": ""}) +
		d.event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
}

func (d *anthropic) toolPiece(_ int, name, arguments string) string {
	return d.open(map[string]any{"type": "tool_use", "id": "toolu_fake", "name": name, "input": map[string]any{}}) +
		d.event("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": arguments}})
}

func (d *anthropic) complaint() string {
	return d.event("error", map[string]any{"error": map[string]any{"type": "overloaded_error", "message": "Overloaded"}})
}

func anthropicReason(finish string) string {
	return map[string]string{"stop": "end_turn", "length": "max_tokens", "tool": "tool_use"}[finish]
}

func (d *anthropic) end(_, output int, finish string) string {
	return d.event("content_block_stop", map[string]any{"index": 0}) +
		d.event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": anthropicReason(finish)},
			"usage": map[string]any{"output_tokens": output}}) +
		d.event("message_stop", map[string]any{})
}

func (*anthropic) whole(model, text string, input, output int, finish string) any {
	return map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
		"content": []any{map[string]any{"type": "text", "text": text}}, "stop_reason": anthropicReason(finish),
		"usage": map[string]any{"input_tokens": input, "output_tokens": output}}
}

type ollama struct{ arguments string }

func (*ollama) contentType() string { return "application/x-ndjson" }

func (*ollama) line(message map[string]any) string {
	message["role"] = "assistant"
	return object(map[string]any{"message": message, "done": false}) + "\n"
}

func (*ollama) begin(string, int) string { return "" }

func (d *ollama) piece(text string) string { return d.line(map[string]any{"content": text}) }

// Ollama sends tool calls whole, so the pieces are collected first.
func (d *ollama) toolPiece(_ int, name, arguments string) string {
	d.arguments += arguments
	if !json.Valid([]byte(d.arguments)) {
		return ""
	}
	return d.line(map[string]any{"content": "", "tool_calls": []any{
		map[string]any{"function": map[string]any{"name": name, "arguments": json.RawMessage(d.arguments)}}}})
}

func (*ollama) complaint() string { return `{"error":"the runner has stopped"}` + "\n" }

func (*ollama) end(input, output int, finish string) string {
	if finish == "tool" {
		finish = "stop"
	}
	return object(map[string]any{"message": map[string]any{"role": "assistant", "content": ""}, "done": true,
		"done_reason": finish, "prompt_eval_count": input, "eval_count": output}) + "\n"
}

func (*ollama) whole(model, text string, input, output int, finish string) any {
	return map[string]any{"model": model, "message": map[string]any{"role": "assistant", "content": text}, "done": true,
		"done_reason": finish, "prompt_eval_count": input, "eval_count": output}
}
