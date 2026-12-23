package server

import (
	"encoding/json"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// openAIFormat writes chat completions.
type openAIFormat struct {
	usage bool // the client wants the token counts at the end of a stream
	head  completion
	calls int
}

type completion struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []openAIChoice `json:"choices"`
	Usage   *openAIUsage   `json:"usage,omitempty"`
}

type openAIChoice struct {
	Index        int            `json:"index"`
	Message      *openAIMessage `json:"message,omitempty"`
	Delta        *openAIMessage `json:"delta,omitempty"`
	FinishReason *chat.Finish   `json:"finish_reason"`
}

type openAIMessage struct {
	Role      string       `json:"role,omitempty"`
	Content   *string      `json:"content,omitempty"`
	ToolCalls []openAICall `json:"tool_calls,omitempty"`
}

type openAICall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type openAIUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func newOpenAIUsage(u chat.Usage) *openAIUsage {
	out := &openAIUsage{PromptTokens: u.AllInput(), CompletionTokens: u.Output, TotalTokens: u.Total()}
	out.PromptTokensDetails.CachedTokens = u.CacheRead
	return out
}

func newOpenAICall(c *chat.ToolCall) openAICall {
	out := openAICall{ID: c.ID, Type: "function"}
	out.Function.Name, out.Function.Arguments = c.Name, c.Arguments
	return out
}

func data(v any) string {
	raw, _ := json.Marshal(v)
	return "data: " + string(raw) + "\n\n"
}

func (f *openAIFormat) chunk(delta openAIMessage, finish *chat.Finish) string {
	chunk := f.head
	chunk.Choices = []openAIChoice{{Delta: &delta, FinishReason: finish}}
	return data(chunk)
}

func (f *openAIFormat) begin(id, model string) string {
	f.head = completion{ID: "chatcmpl-" + id, Object: "chat.completion.chunk", Created: time.Now().Unix(), Model: model}
	empty := ""
	return f.chunk(openAIMessage{Role: "assistant", Content: &empty}, nil)
}

func (f *openAIFormat) event(event chat.Event) string {
	switch {
	case event.Text != "":
		return f.chunk(openAIMessage{Content: &event.Text}, nil)
	case event.ToolCall != nil:
		call, index := newOpenAICall(event.ToolCall), f.calls
		call.Index = &index
		f.calls++
		return f.chunk(openAIMessage{ToolCalls: []openAICall{call}}, nil)
	}
	return "" // this format has no place for thinking
}

func (f *openAIFormat) end(finish chat.Finish, usage chat.Usage) string {
	lines := f.chunk(openAIMessage{}, &finish)
	if f.usage {
		chunk := f.head
		chunk.Choices, chunk.Usage = []openAIChoice{}, newOpenAIUsage(usage)
		lines += data(chunk)
	}
	return lines + "data: [DONE]\n\n"
}

func (f *openAIFormat) ping() string { return ": still here\n\n" }

func (f *openAIFormat) broken(p problem) string { return data(f.problem(p)) }

func (f *openAIFormat) problem(p problem) any {
	return map[string]any{"error": map[string]any{"message": p.message, "type": p.code, "code": p.code, "param": nil}}
}

func (f *openAIFormat) whole(id, model string, events []chat.Event, finish chat.Finish, usage chat.Usage) any {
	message, text := &openAIMessage{Role: "assistant"}, ""
	for _, event := range events {
		text += event.Text
		if event.ToolCall != nil {
			message.ToolCalls = append(message.ToolCalls, newOpenAICall(event.ToolCall))
		}
	}
	message.Content = &text
	return completion{ID: "chatcmpl-" + id, Object: "chat.completion", Created: time.Now().Unix(), Model: model,
		Choices: []openAIChoice{{Message: message, FinishReason: &finish}}, Usage: newOpenAIUsage(usage)}
}
