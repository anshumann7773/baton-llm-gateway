package provider

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// openAI speaks the Chat Completions API, which many other providers and local
// servers offer too.
type openAI struct{ api }

// mostCalls is far more tools than a model calls at once.
const mostCalls = 1000

type openAIChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Refusal          string `json:"refusal"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens     int `json:"cached_tokens"`
			CacheWriteTokens int `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error json.RawMessage `json:"error"`
}

func (p openAI) Stream(ctx context.Context, model Model, req *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		header := http.Header{}
		if p.key != "" {
			header.Set("Authorization", "Bearer "+p.key)
		}
		body, err := p.post(ctx, "/chat/completions", header, openAIBody(model, req))
		if err != nil {
			yield(chat.Event{}, err)
			return
		}
		defer body.Close()

		var calls []*chat.ToolCall
		var finish chat.Finish
		for data, err := range serverSentEvents(ctx, body) {
			if err != nil {
				yield(chat.Event{}, err)
				return
			}
			if string(data) == "[DONE]" {
				break
			}
			var chunk openAIChunk
			if err := json.Unmarshal(data, &chunk); err != nil {
				yield(chat.Event{}, &Error{Kind: CutOff, Message: "unreadable data in the stream"})
				return
			}
			if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
				yield(chat.Event{}, streamError(data))
				return
			}
			if u := chunk.Usage; u != nil {
				cached, written := u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.CacheWriteTokens
				usage := chat.Usage{
					Input:      u.PromptTokens - cached - written,
					CacheRead:  cached,
					CacheWrite: written,
					Output:     u.CompletionTokens,
				}
				if req.LongCache() {
					usage.CacheWrite, usage.CacheWriteLong = 0, written
				}
				usage = usage.Plausible()
				if !yield(chat.Event{Usage: &usage}, nil) {
					return
				}
			}
			for _, choice := range chunk.Choices {
				delta := choice.Delta
				if text := delta.Content + delta.Refusal; text != "" && !yield(chat.Event{Text: text}, nil) {
					return
				}
				for _, c := range delta.ToolCalls {
					if c.Index < 0 || c.Index > mostCalls {
						yield(chat.Event{}, &Error{Kind: CutOff, Message: "a tool call with an impossible number"})
						return
					}
					for len(calls) <= c.Index {
						calls = append(calls, nil)
					}
					if calls[c.Index] == nil {
						calls[c.Index] = &chat.ToolCall{}
					}
					call := calls[c.Index]
					if c.ID != "" {
						call.ID = c.ID
					}
					call.Name += c.Function.Name
					call.Arguments += c.Function.Arguments
				}
				busy := len(delta.ToolCalls) > 0 || delta.Reasoning != "" || delta.ReasoningContent != ""
				if busy && !yield(chat.Event{Working: true}, nil) {
					return
				}
				if choice.FinishReason != "" {
					finish = chat.Finish(choice.FinishReason)
				}
			}
		}
		if finish == "" {
			yield(chat.Event{}, broken(ctx, CutOff, errNoEnd))
			return
		}
		for _, call := range calls {
			if call == nil {
				continue // some servers leave numbers out
			}
			if !yield(chat.Event{ToolCall: call}, nil) {
				return
			}
		}
		yield(chat.Event{Finish: finish}, nil)
	}
}

func openAIBody(model Model, req *chat.Request) map[string]any {
	body := sameFormat(req, chat.OpenAI, model)
	body["model"] = model.Name
	body["messages"] = openAIMessages(req)
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	body["max_completion_tokens"] = req.MaxTokens
	addSampling(body, req, model)
	if len(req.Stop) > 0 && !model.drops("stop") {
		body["stop"] = req.Stop
	}
	if last := req.Messages[len(req.Messages)-1]; model.Prefill && last.Role == chat.Assistant {
		// vLLM has to be told to carry on. Others do so by themselves.
		body["continue_final_message"] = true
		body["add_generation_prompt"] = false
	}
	var tools []any
	for _, t := range req.Tools {
		if t.Raw != nil {
			continue
		}
		function := map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters}
		if t.Strict {
			function["strict"] = true
		}
		tools = append(tools, map[string]any{"type": "function", "function": function})
	}
	if len(tools) > 0 {
		body["tools"] = tools
		switch c := req.ToolChoice; c.Mode {
		case "":
		case "tool":
			body["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": c.Name}}
		default:
			body["tool_choice"] = c.Mode
		}
		if req.ToolChoice.NoParallel {
			body["parallel_tool_calls"] = false
		}
	}
	if s := req.Schema; s != nil {
		if s.Definition == nil {
			body["response_format"] = map[string]any{"type": "json_object"}
		} else {
			body["response_format"] = map[string]any{"type": "json_schema",
				"json_schema": map[string]any{"name": s.Name, "schema": s.Definition, "strict": s.Strict}}
		}
	}
	return body
}

func openAIMessages(req *chat.Request) []any {
	var out []any
	for _, m := range req.Messages {
		var content, calls []any
		for _, part := range m.Parts {
			switch {
			case part.Image != nil:
				content = append(content, openAIImage(*part.Image))
			case part.ToolCall != nil:
				c := part.ToolCall
				calls = append(calls, map[string]any{"id": c.ID, "type": "function",
					"function": map[string]any{"name": c.Name, "arguments": c.Arguments}})
			case part.ToolResult != nil:
				r := part.ToolResult
				result := []any{map[string]any{"type": "text", "text": r.Text}}
				for _, image := range r.Images {
					result = append(result, openAIImage(image))
				}
				out = append(out, map[string]any{"role": "tool", "tool_call_id": r.ID, "content": result})
			case part.Text != "":
				content = append(content, map[string]any{"type": "text", "text": part.Text})
			}
		}
		if len(content) == 0 && len(calls) == 0 {
			continue
		}
		message := map[string]any{"role": m.Role}
		if len(content) > 0 {
			message["content"] = content
			if only := content[0].(map[string]any); len(content) == 1 && only["type"] == "text" {
				message["content"] = only["text"] // some local servers read only plain text
			}
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
		out = append(out, message)
	}
	return out
}

func openAIImage(image chat.Image) map[string]any {
	url := image.URL
	if image.Data != "" {
		url = "data:" + image.MediaType + ";base64," + image.Data
	}
	inner := map[string]any{"url": url}
	if image.Detail != "" {
		inner["detail"] = image.Detail
	}
	return map[string]any{"type": "image_url", "image_url": inner}
}
