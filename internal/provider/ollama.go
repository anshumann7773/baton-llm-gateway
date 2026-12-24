package provider

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"iter"
	"net/http"
	"slices"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// ollama speaks Ollama's own API rather than its OpenAI copy, because only this
// one promises to carry on from a begun answer.
type ollama struct{ api }

type ollamaLine struct {
	Message struct {
		Content   string `json:"content"`
		Thinking  string `json:"thinking"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount int    `json:"prompt_eval_count"`
	EvalCount       int    `json:"eval_count"`
	Error           string `json:"error"`
}

func (p ollama) Stream(ctx context.Context, model Model, req *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		if hasLinkedImage(req) {
			yield(chat.Event{}, &Error{Kind: Unsuited, Message: "Ollama can't fetch an image from a link"})
			return
		}
		header := http.Header{}
		if p.key != "" {
			header.Set("Authorization", "Bearer "+p.key)
		}
		body, err := p.post(ctx, "/api/chat", header, ollamaBody(model, req))
		if err != nil {
			yield(chat.Event{}, err)
			return
		}
		defer body.Close()

		calls := 0
		for data, err := range lines(ctx, body) {
			if err != nil {
				yield(chat.Event{}, err)
				return
			}
			var line ollamaLine
			if err := json.Unmarshal(data, &line); err != nil {
				yield(chat.Event{}, &Error{Kind: CutOff, Message: "unreadable data in the stream"})
				return
			}
			if line.Error != "" {
				yield(chat.Event{}, &Error{Kind: ServerError, Message: line.Error})
				return
			}
			if line.Message.Content != "" && !yield(chat.Event{Text: line.Message.Content}, nil) {
				return
			}
			if line.Message.Thinking != "" && !yield(chat.Event{Working: true}, nil) {
				return
			}
			for _, c := range line.Message.ToolCalls {
				calls++
				call := &chat.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: string(c.Function.Arguments)}
				if call.ID == "" {
					call.ID = "call_" + rand.Text()[:16]
				}
				if !yield(chat.Event{ToolCall: call}, nil) {
					return
				}
			}
			if line.Done {
				usage := chat.Usage{Input: line.PromptEvalCount, Output: line.EvalCount}.Plausible()
				if !yield(chat.Event{Usage: &usage}, nil) {
					return
				}
				finish := chat.Stop
				switch {
				case calls > 0:
					finish = chat.ToolCalls
				case line.DoneReason == "length":
					finish = chat.Length
				}
				yield(chat.Event{Finish: finish}, nil)
				return
			}
		}
		yield(chat.Event{}, broken(ctx, CutOff, errNoEnd))
	}
}

func ollamaBody(model Model, req *chat.Request) map[string]any {
	options := map[string]any{"num_predict": req.MaxTokens}
	addSampling(options, req, model)
	if len(req.Stop) > 0 {
		options["stop"] = req.Stop
	}
	if seed, ok := req.Extra["seed"]; ok {
		options["seed"] = seed
	}
	body := map[string]any{"model": model.Name, "messages": ollamaMessages(req), "stream": true, "options": options}
	var tools []any
	for _, t := range req.Tools {
		if t.Raw == nil && req.ToolChoice.Mode != "none" {
			tools = append(tools, map[string]any{"type": "function",
				"function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters}})
		}
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if s := req.Schema; s != nil {
		body["format"] = "json"
		if s.Definition != nil {
			body["format"] = s.Definition
		}
	}
	return body
}

func hasLinkedImage(req *chat.Request) bool {
	return slices.ContainsFunc(req.Messages, func(m chat.Message) bool {
		return slices.ContainsFunc(m.Parts, func(p chat.Part) bool { return p.Image != nil && p.Image.Data == "" })
	})
}

func ollamaMessages(req *chat.Request) []any {
	names := map[string]string{} // Ollama wants the tool's name with a result, not the call's ID
	var out []any
	for _, m := range req.Messages {
		message := map[string]any{"role": m.Role}
		if text := m.Text(); text != "" {
			message["content"] = text
		}
		var images []string
		var calls []any
		for _, part := range m.Parts {
			switch {
			case part.Image != nil:
				images = append(images, part.Image.Data)
			case part.ToolCall != nil:
				c := part.ToolCall
				names[c.ID] = c.Name
				arguments := json.RawMessage(c.Arguments)
				if !json.Valid(arguments) {
					arguments = json.RawMessage("{}")
				}
				calls = append(calls, map[string]any{"function": map[string]any{"name": c.Name, "arguments": arguments}})
			case part.ToolResult != nil:
				out = append(out, map[string]any{"role": "tool", "tool_name": names[part.ToolResult.ID], "content": part.ToolResult.Text})
			}
		}
		if len(images) > 0 {
			message["images"] = images
		}
		if len(calls) > 0 {
			message["tool_calls"] = calls
		}
		if len(message) > 1 {
			out = append(out, message)
		}
	}
	return out
}
