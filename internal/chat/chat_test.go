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
