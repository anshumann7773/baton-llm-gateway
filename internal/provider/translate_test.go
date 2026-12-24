package provider

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// sent returns the body a provider gets for a client's request.
func sent(t *testing.T, kind string, model Model, req *chat.Request) map[string]any {
	t.Helper()
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	p, err := New(kind, server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	for range p.Stream(t.Context(), model, req) {
	}
	return body
}

func same(t *testing.T, got any, want string) {
	t.Helper()
	var wanted any
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wanted) {
		raw, _ := json.Marshal(got)
		t.Errorf("\n got: %s\nwant: %s", raw, want)
	}
}

const openAIConversation = `{
	"model": "smart", "max_tokens": 50, "temperature": 0.5, "stop": "END", "seed": 7,
	"tool_choice": "required", "parallel_tool_calls": false,
	"messages": [
		{"role": "system", "content": "Be brief."},
		{"role": "user", "content": [{"type": "text", "text": "Look"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA"}}]},
		{"role": "assistant", "content": null, "tool_calls": [
			{"id": "a", "type": "function", "function": {"name": "f", "arguments": "{\"x\":1}"}},
			{"id": "b", "type": "function", "function": {"name": "g", "arguments": "{}"}}]},
		{"role": "tool", "tool_call_id": "a", "content": "one"},
		{"role": "tool", "tool_call_id": "b", "content": "two"}],
	"tools": [{"type": "function", "function": {"name": "f", "description": "does f", "parameters": {"type": "object"}}}]}`

func parsed(t *testing.T, parse func([]byte) (*chat.Request, chat.StreamWish, error), raw string) *chat.Request {
	t.Helper()
	req, _, err := parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestOpenAIToAnthropic(t *testing.T) {
	body := sent(t, "anthropic", Model{Name: "claude", Drop: []string{"temperature"}}, parsed(t, chat.ParseOpenAI, openAIConversation))
	same(t, body, `{
		"model": "claude", "max_tokens": 50, "stream": true, "stop_sequences": ["END"],
		"tool_choice": {"type": "any", "disable_parallel_tool_use": true},
		"system": [{"type": "text", "text": "Be brief."}],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "Look"}, {"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "AAAA"}}]},
			{"role": "assistant", "content": [{"type": "tool_use", "id": "a", "name": "f", "input": {"x": 1}}, {"type": "tool_use", "id": "b", "name": "g", "input": {}}]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "a", "content": [{"type": "text", "text": "one"}]},
				{"type": "tool_result", "tool_use_id": "b", "content": [{"type": "text", "text": "two"}]}]}],
		"tools": [{"name": "f", "description": "does f", "input_schema": {"type": "object"}}]}`)
}

func TestOpenAIToOllama(t *testing.T) {
	body := sent(t, "ollama", Model{Name: "qwen"}, parsed(t, chat.ParseOpenAI, openAIConversation))
	same(t, body, `{
		"model": "qwen", "stream": true, "options": {"num_predict": 50, "temperature": 0.5, "stop": ["END"], "seed": 7},
		"messages": [
			{"role": "system", "content": "Be brief."},
			{"role": "user", "content": "Look", "images": ["AAAA"]},
			{"role": "assistant", "tool_calls": [{"function": {"name": "f", "arguments": {"x": 1}}}, {"function": {"name": "g", "arguments": {}}}]},
			{"role": "tool", "tool_name": "f", "content": "one"},
			{"role": "tool", "tool_name": "g", "content": "two"}],
		"tools": [{"type": "function", "function": {"name": "f", "description": "does f", "parameters": {"type": "object"}}}]}`)
}

// Fields the gateway doesn't know pass through to a provider with the same API.
func TestOpenAIToOpenAI(t *testing.T) {
	body := sent(t, "openai", Model{Name: "gpt"}, parsed(t, chat.ParseOpenAI, openAIConversation))
	if body["seed"] != 7.0 || body["max_completion_tokens"] != 50.0 || body["tool_choice"] != "required" {
		t.Fatalf("%v", body)
	}
	if n := len(body["messages"].([]any)); n != 5 {
		t.Fatalf("%d messages", n)
	}
}

const anthropicConversation = `{
	"model": "smart", "max_tokens": 50, "thinking": {"type": "adaptive"},
	"system": [{"type": "text", "text": "Be brief.", "cache_control": {"type": "ephemeral"}}],
	"messages": [
		{"role": "user", "content": "Hi"},
		{"role": "assistant", "content": [
			{"type": "thinking", "thinking": "", "signature": "xyz"},
			{"type": "text", "text": "I'll look."},
			{"type": "tool_use", "id": "a", "name": "f", "input": {"x": 1}}]},
		{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "a", "content": "no", "is_error": true}, {"type": "text", "text": "Well?"}]}],
	"tools": [{"name": "f", "input_schema": {"type": "object"}}, {"type": "web_search_20260318", "name": "web_search"}],
	"tool_choice": {"type": "tool", "name": "f"}}`

// Nothing may be lost on the way from an API to itself.
func TestAnthropicToAnthropic(t *testing.T) {
	body := sent(t, "anthropic", Model{Name: "claude"}, parsed(t, chat.ParseAnthropic, anthropicConversation))
	same(t, body, `{
		"model": "claude", "max_tokens": 50, "stream": true, "thinking": {"type": "adaptive"},
		"system": [{"type": "text", "text": "Be brief.", "cache_control": {"type": "ephemeral"}}],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "Hi"}]},
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "", "signature": "xyz"},
				{"type": "text", "text": "I'll look."},
				{"type": "tool_use", "id": "a", "name": "f", "input": {"x": 1}}]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "a", "content": [{"type": "text", "text": "no"}], "is_error": true},
				{"type": "text", "text": "Well?"}]}],
		"tools": [{"name": "f", "input_schema": {"type": "object"}}, {"type": "web_search_20260318", "name": "web_search"}],
		"tool_choice": {"type": "tool", "name": "f"}}`)
}

func TestAnthropicToOpenAI(t *testing.T) {
	body := sent(t, "openai", Model{Name: "gpt"}, parsed(t, chat.ParseAnthropic, anthropicConversation))
	same(t, body, `{
		"model": "gpt", "stream": true, "stream_options": {"include_usage": true}, "max_completion_tokens": 50,
		"messages": [
			{"role": "system", "content": "Be brief."},
			{"role": "user", "content": "Hi"},
			{"role": "assistant", "content": "I'll look.", "tool_calls": [{"id": "a", "type": "function", "function": {"name": "f", "arguments": "{\"x\": 1}"}}]},
			{"role": "tool", "tool_call_id": "a", "content": [{"type": "text", "text": "no"}]},
			{"role": "user", "content": "Well?"}],
		"tools": [{"type": "function", "function": {"name": "f", "description": "", "parameters": {"type": "object"}}}],
		"tool_choice": {"type": "function", "function": {"name": "f"}}}`)
}

func TestErrorKinds(t *testing.T) {
	for _, test := range []struct {
		status int
		body   string
		want   Kind
	}{
		{429, `{"error":{"type":"rate_limit_error","message":"m"}}`, RateLimited},
		{429, `{"error":{"code":"insufficient_quota","message":"m"}}`, Misconfigured},
		{529, `{"error":{"type":"overloaded_error","message":"m"}}`, Overloaded},
		{500, `not json`, ServerError},
		{401, `{"error":{"message":"m"}}`, Misconfigured},
		{404, `{"error":"model not found"}`, Misconfigured},
		{400, `{"error":{"message":"m"}}`, BadRequest},
		{400, `{"error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, Unsuited},
		{400, `{"error":{"code":"context_length_exceeded","message":"m"}}`, Unsuited},
		{400, `{"error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the API"}}`, Misconfigured},
		{413, ``, Unsuited},
	} {
		code, message := errorText([]byte(test.body))
		if got := kindOf(test.status, code, message); got != test.want {
			t.Errorf("HTTP %d %s: %s, want %s", test.status, test.body, got, test.want)
		}
	}
}

// A broken provider must not bring the gateway down.
func TestImpossibleToolCall(t *testing.T) {
	for _, index := range []string{"-1", "2000000000"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `data: {"choices": [{"delta": {"tool_calls": [{"index": `+index+`, "id": "a"}]}}]}`+"\n\n")
		}))
		defer server.Close()
		p, _ := New("openai", server.URL, "")
		var last error
		for _, err := range p.Stream(t.Context(), Model{}, parsed(t, chat.ParseOpenAI, openAIConversation)) {
			last = err
		}
		var cause *Error
		if !errors.As(last, &cause) || cause.Kind != CutOff {
			t.Errorf("%s: %v", index, last)
		}
	}
}

// Some servers start counting at 1, or leave a number out.
func TestGapBetweenToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `data: {"choices": [{"delta": {"tool_calls": [{"index": 1, "id": "a", "function": {"name": "f", "arguments": "{}"}}]}, "finish_reason": "tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	p, _ := New("openai", server.URL, "")
	var calls []chat.ToolCall
	for event, err := range p.Stream(t.Context(), Model{}, parsed(t, chat.ParseOpenAI, openAIConversation)) {
		if err != nil {
			t.Fatal(err)
		}
		if event.ToolCall != nil {
			calls = append(calls, *event.ToolCall)
		}
	}
	if len(calls) != 1 || calls[0].ID != "a" {
		t.Fatalf("got %+v", calls)
	}
}
