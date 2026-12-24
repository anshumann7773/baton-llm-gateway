package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// answers is a network on which every request gets the same answer.
type answers []byte

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	io.Copy(io.Discard, r.Body)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(a)), Request: r}, nil
}

func over(network http.RoundTripper) map[string]Provider {
	api := api{url: "http://provider", client: &http.Client{Transport: network}}
	return map[string]Provider{"openai": openAI{api}, "anthropic": anthropic{api}, "ollama": ollama{api}}
}

// Whatever a provider sends, the gateway must survive it, and an answer has to
// end with a reason or an error, once.
func FuzzAnswers(f *testing.F) {
	for _, seed := range []string{
		`data: {"choices": [{"delta": {"content": "Hi", "tool_calls": [{"index": 0, "id": "a", "function": {"name": "f", "arguments": "{}"}}]}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 5}}` + "\n\ndata: [DONE]\n",
		`data: {"type": "message_start", "message": {"usage": {"input_tokens": 5}}}` + "\n" +
			`data: {"type": "content_block_start", "index": 0, "content_block": {"type": "tool_use", "id": "a", "name": "f"}}` + "\n" +
			`data: {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "{}"}}` + "\n" +
			`data: {"type": "content_block_stop", "index": 0}` + "\n" +
			`data: {"type": "message_delta", "delta": {"stop_reason": "tool_use"}, "usage": {"output_tokens": 3}}` + "\n" + `data: {"type": "message_stop"}`,
		`data: {"type": "content_block_start", "content_block": {"type": "thinking", "thinking": ""}}` + "\n" +
			`data: {"type": "content_block_delta", "delta": {"type": "signature_delta", "signature": "x"}}` + "\n" + `data: {"type": "content_block_stop"}`,
		`{"message": {"content": "Hi", "tool_calls": [{"function": {"name": "f", "arguments": {}}}]}, "done": true, "done_reason": "stop", "eval_count": 3}`,
		`data: {"choices": [{"finish_reason": "stop"}], "usage": {"prompt_tokens": 1, "completion_tokens": -5, "prompt_tokens_details": {"cached_tokens": 9}}}`,
		`data: {"type": "message_start", "message": {"usage": {"input_tokens": -5, "cache_creation_input_tokens": 1, "cache_creation": {"ephemeral_1h_input_tokens": 9}}}}`,
		`{"done": true, "prompt_eval_count": -5, "eval_count": -3}`,
		`data: {"error": {"message": "no"}}`, `data: null`, `null`,
	} {
		f.Add([]byte(seed))
	}
	req, _, err := chat.ParseOpenAI([]byte(openAIConversation))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, answer []byte) {
		for name, p := range over(answers(answer)) {
			ended := false
			for event, err := range p.Stream(context.Background(), Model{}, req) {
				if ended {
					t.Fatalf("%s: something came after the end", name)
				}
				ended = err != nil || event.Finish != ""
				if event.Usage != nil && (event.Usage.AllInput() < 0 || event.Usage.Output < 0) {
					t.Fatalf("%s: negative usage: %+v", name, *event.Usage)
				}
			}
			if !ended {
				t.Fatalf("%s: the answer has no end", name)
			}
		}
	})
}

// Whatever a client sends, it is refused or can be turned into a request for
// every provider.
func FuzzRequests(f *testing.F) {
	f.Add([]byte(openAIConversation))
	f.Add([]byte(anthropicConversation))
	providers := over(answers(nil))
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, parse := range []func([]byte) (*chat.Request, chat.StreamWish, error){chat.ParseOpenAI, chat.ParseAnthropic} {
			req, _, err := parse(body)
			if err != nil {
				continue
			}
			if most, guess := req.MaxInput(5000), req.GuessInput(); most < guess || guess < 0 {
				t.Fatalf("at most %d tokens, but %d are likely", most, guess)
			}
			for name, p := range providers {
				for _, err := range p.Stream(context.Background(), Model{}, req) {
					if e, ok := err.(*Error); ok && e.Kind == BadRequest {
						t.Errorf("%s: %v", name, err)
					}
				}
			}
			if _, err := json.Marshal(req); err != nil {
				t.Error(err)
			}
		}
	})
}
