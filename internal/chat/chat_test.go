package chat

import (
	"strings"
	"testing"
)

// Options that raise the price would get around the budgets.
func TestDearerOptionsAreRefused(t *testing.T) {
	const messages = `"model": "m", "max_tokens": 5, "messages": [{"role": "user", "content": "x"}]`
	for option, fine := range map[string]bool{
		`"service_tier": "auto"`: true, `"service_tier": null`: true, `"service_tier": "flex"`: true,
		`"service_tier": "priority"`: false, `"service_tier": "fast"`: false,
		`"speed": "standard"`: true, `"speed": "fast"`: false,
		`"inference_geo": "global"`: true, `"inference_geo": "us"`: false,
	} {
		for name, parse := range map[string]func([]byte) (*Request, StreamWish, error){"OpenAI": ParseOpenAI, "Anthropic": ParseAnthropic} {
			if _, _, err := parse([]byte("{" + messages + "," + option + "}")); (err == nil) != fine {
				t.Errorf("%s, %s: %v", name, option, err)
			}
		}
	}
}

// What can't work is refused at once, with a reason, before a provider is asked.
func TestMistakesAreNamed(t *testing.T) {
	const user = `"messages": [{"role": "user", "content": "x"}]`
	for _, test := range []struct {
		parse      func([]byte) (*Request, StreamWish, error)
		body, want string
	}{
		{ParseOpenAI, `{` + user + `}`, "model is missing"},
		{ParseOpenAI, `{"model": "m", "messages": []}`, "messages is empty"},
		{ParseOpenAI, `{"model": "m", "messages": [{"role": "boss", "content": "x"}]}`, `messages[0]: unknown role "boss"`},
		{ParseOpenAI, `{"model": "m", "max_tokens": -1, ` + user + `}`, "max_tokens must be positive"},
		{ParseAnthropic, `{"model": "m", "max_tokens": -1, ` + user + `}`, "max_tokens must be positive"},
		{ParseOpenAI, `{"model": "m", "n": 2, ` + user + `}`, "n must be 1"},
		{ParseOpenAI, `{"model": "m", "stop": 5, ` + user + `}`, "stop: must be"},
		{ParseOpenAI, `{"model": "m", "tools": [{"type": "function"}], ` + user + `}`, "tools[0] has no name"},
		{ParseAnthropic, `{"model": "m", "tools": [{"input_schema": {}}], ` + user + `}`, "tools[0] has no name"},
		{ParseOpenAI, `{"model": "m", "tool_choice": "banana", ` + user + `}`, `tool_choice can't be "banana"`},
		{ParseAnthropic, `{"model": "m", "tool_choice": {"type": "banana"}, ` + user + `}`, `tool_choice of type "banana"`},
		{ParseAnthropic, `{"model": "m", "messages": [{"role": "user", "content": [{"type": "video"}]}]}`, `content of type "video"`},
	} {
		if _, _, err := test.parse([]byte(test.body)); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %s", test.body, err, test.want)
		}
	}
}

func TestMostInput(t *testing.T) {
	const image = `{"type": "image_url", "image_url": {"url": "https://example.com/a.png", "detail": "low"}}`
	const start, end = `{"model": "m", "messages": [{"role": "user", "content": [`, `]}]`
	count := func(body string) int {
		r, _, err := ParseOpenAI([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return r.MaxInput(7000)
	}
	text := count(start + `{"type": "text", "text": "hello"}` + end + "}")
	if got := count(start + `{"type": "text", "text": "hello"},` + image + "," + image + end + "}"); got != text+14000 {
		t.Errorf("two images make %d of %d", got, text)
	}
	// Even a field nobody here has heard of may end up in the prompt.
	extra := strings.Repeat("x", 500)
	if got := count(start + `{"type": "text", "text": "hello"}` + end + `, "functions": "` + extra + `"}`); got < text+500 {
		t.Errorf("an unknown field makes %d of %d", got, text)
	}
}

func TestLongCache(t *testing.T) {
	for part, want := range map[string]bool{
		``: false,
		`, "cache_control": {"type": "ephemeral"}`:              false,
		`, "cache_control": {"type": "ephemeral", "ttl": "5m"}`: false,
		`, "cache_control": {"type": "ephemeral", "ttl": "1h"}`: true,
	} {
		r, _, err := ParseAnthropic([]byte(`{"model": "m", "messages": [{"role": "user", "content": [{"type": "text", "text": "x"` + part + `}]}]}`))
		if err != nil || r.LongCache() != want {
			t.Errorf("%q: %v, %v", part, r, err)
		}
	}
}
