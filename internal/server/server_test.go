package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/config"
	"github.com/anshumann7773/baton-llm-gateway/internal/fake"
	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

const length = 60

var prices = money.Prices{Input: 1, Output: 5}

type gateway struct {
	*httptest.Server
	fakes map[string]*fake.Provider
	store *limits.Memory
}

// start runs a gateway with one fake provider of each kind, and a route that
// tries them one after the other.
func start(t testing.TB, change func(*config.Config)) *gateway {
	g := &gateway{fakes: map[string]*fake.Provider{}, store: limits.NewMemory()}
	c := &config.Config{
		AdminKey:  "admin",
		Timeouts:  config.Timeouts{FirstWord: 4 * time.Second, Silence: 3 * time.Second, Total: 30 * time.Second},
		MaxTokens: config.MaxTokens{Default: 200, Most: 1000},
		Providers: map[string]config.Provider{},
		Routes:    map[string][]config.Target{},
		Teams: map[string]config.Team{"red": {Limits: config.Limits{Budget: 1000, Per: limits.Forever},
			Keys: []config.Key{{Name: "app", SHA256: Hash("secret")}}}},
	}
	for _, kind := range []string{"openai", "anthropic", "ollama"} {
		f := &fake.Provider{Length: length}
		upstream := httptest.NewUnstartedServer(f)
		upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
		upstream.Start()
		t.Cleanup(upstream.Close)
		g.fakes[kind] = f
		c.Providers[kind] = config.Provider{Kind: kind, URL: config.Text(upstream.URL)}
		target := config.Target{Model: kind + "/m", Price: &prices}
		c.Routes["smart"] = append(c.Routes["smart"], target)
		c.Routes[kind] = []config.Target{target}
	}
	if change != nil {
		change(c)
	}
	s, err := New(c, g.store)
	if err != nil {
		t.Fatal(err)
	}
	g.Server = httptest.NewServer(s.Handler())
	t.Cleanup(g.Close)
	return g
}

func (g *gateway) post(t testing.TB, path, body string) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", g.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := g.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(raw)
}

func (g *gateway) spending(t testing.TB) limits.Spending {
	// The books are closed right after the client has its answer.
	for range 100 {
		s, _ := g.store.Spending(t.Context(), limits.Scope{Name: "team red", Period: limits.Forever})
		if s.Held == 0 {
			return s
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("money is still set aside")
	panic("unreachable")
}

// read puts a stream together and tells whether it was ended as it should be.
func read(path, body string) (text string, complete bool) {
	for scanner := bufio.NewScanner(strings.NewReader(body)); scanner.Scan(); {
		data, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			return text, true
		}
		var chunk struct {
			Type  string
			Delta struct{ Text string }

			Choices []struct {
				Delta struct{ Content string }
			}
		}
		json.Unmarshal([]byte(data), &chunk)
		text += chunk.Delta.Text
		for _, c := range chunk.Choices {
			text += c.Delta.Content
		}
		if chunk.Type == "message_stop" {
			return text, true
		}
	}
	return text, false
}

func body(route, question string, stream bool) string {
	raw, _ := json.Marshal(map[string]any{"model": route, "stream": stream, "max_tokens": 200,
		"messages": []any{map[string]any{"role": "user", "content": question}}})
	return string(raw)
}

var paths = []string{"/v1/chat/completions", "/v1/messages"}

// Every provider fails in every way it can, at random, while many clients ask.
// Each answer must be whole or end with an error, never just stop. In the end
// the gateway's books are compared with the bills of the providers.
func TestChaos(t *testing.T) {
	g := start(t, func(c *config.Config) { c.Hedge = 0.05 })
	for _, f := range g.fakes {
		f.Set(fake.Faults{Refuse: .05, RateLimit: .002, Cut: .1, End: .05, Complain: .05, Stall: .01, Clumsy: .2, Slow: .01, SlowBy: time.Minute})
	}
	var mu sync.Mutex
	whole, failed := 0, 0
	var wg sync.WaitGroup
	for worker := range 32 {
		wg.Go(func() {
			for i := range 40 {
				path, question := paths[rand.IntN(2)], fmt.Sprintf("question %d of %d", i, worker)
				status, _, answer := g.post(t, path, body("smart", question, true))
				text, complete := read(path, answer)
				want := fake.Answer(question, length)
				mu.Lock()
				switch {
				case status == http.StatusOK && complete && text == want:
					whole++
				case !complete && strings.Contains(answer, `"error"`) && strings.HasPrefix(want, text):
					failed++
				default:
					t.Errorf("HTTP %d, complete: %v\n got: %s\nwant: %s", status, complete, text, want)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if whole < 1200 {
		t.Errorf("only %d of 1280 answers were completed", whole)
	}
	var billed money.Nano
	for _, f := range g.fakes {
		b := f.Bill()
		billed += money.Dollars((float64(b.Input)*prices.Input + float64(b.Output)*prices.Output) / 1e6)
	}
	booked := g.spending(t).Spent
	t.Logf("%d whole, %d ended with an error; billed %v, booked %v", whole, failed, billed, booked)
	if ratio := float64(booked) / float64(billed); ratio < .95 || ratio > 1.1 {
		t.Errorf("booked %.3f times what was billed", ratio)
	}
}

func TestBooksMatchTheBillWithoutFaults(t *testing.T) {
	g := start(t, nil)
	for i := range 30 {
		g.post(t, paths[i%2], body([]string{"openai", "anthropic", "ollama"}[i%3], fmt.Sprint(i), i%4 < 2))
	}
	var want money.Nano
	for _, f := range g.fakes {
		b := f.Bill()
		if b.Requests != 10 {
			t.Fatalf("%+v", b)
		}
		want += money.Nano(b.Input*1000 + b.Output*5000)
	}
	if got := g.spending(t).Spent; got != want {
		t.Fatalf("booked %d, billed %d", got, want)
	}
}

func TestWholeAnswer(t *testing.T) {
	g := start(t, nil)
	_, header, raw := g.post(t, paths[0], body("smart", "hi", false))
	var c struct {
		Choices []struct {
			Message      struct{ Content string }
			FinishReason string `json:"finish_reason"`
		}
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		}
	}
	json.Unmarshal([]byte(raw), &c)
	want := fake.Answer("hi", length)
	if c.Choices[0].Message.Content != want || c.Choices[0].FinishReason != "stop" || c.Usage.CompletionTokens != len(strings.Fields(want)) {
		t.Fatal(raw)
	}
	if header.Get("X-Baton-Target") != "openai/m" {
		t.Fatal(header)
	}
	_, _, raw = g.post(t, paths[1], body("smart", "hi", false))
	var m struct {
		Content    []struct{ Type, Text string }
		StopReason string `json:"stop_reason"`
	}
	json.Unmarshal([]byte(raw), &m)
	if len(m.Content) != 1 || m.Content[0].Text != fake.Answer("hi", length) || m.StopReason != "end_turn" {
		t.Fatal(raw)
	}
}

func TestRefusals(t *testing.T) {
	g := start(t, func(c *config.Config) {
		red := c.Teams["red"]
		red.Budget, red.RequestsPerMinute, red.Routes = 0.002, 3, []string{"smart"}
		c.Teams["red"] = red
	})
	// Up to 200 tokens of answer cost up to $0.001, and the budget is $0.002.
	for _, test := range []struct {
		name, body string
		status     int
	}{
		{"not JSON", "{", 400},
		{"no messages", `{"model":"smart","messages":[]}`, 400},
		{"unknown route", body("other", "x", true), 404},
		{"route of another team", body("openai", "x", true), 404},
		{"too dear", strings.Replace(body("smart", "x", true), `"max_tokens":200`, `"max_tokens":900`, 1), 402},
		{"fine", body("smart", "x", true), 200},
		{"fine", body("smart", "x", true), 200},
	} {
		status, header, raw := g.post(t, paths[0], test.body)
		if status != test.status || status != 200 && !strings.Contains(raw, `"message"`) {
			t.Fatalf("%s: HTTP %d %s", test.name, status, raw)
		}
		if status == 402 && header.Get("X-Should-Retry") != "false" {
			t.Fatal("the clients would try again")
		}
		g.spending(t)
	}
	for _, key := range []string{"", "wrong", "admin"} {
		req, _ := http.NewRequest("POST", g.URL+paths[1], strings.NewReader(body("smart", "x", true)))
		req.Header.Set("X-Api-Key", key)
		resp, err := g.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("key %q: HTTP %d", key, resp.StatusCode)
		}
	}
}

func TestRequestLimit(t *testing.T) {
	g := start(t, func(c *config.Config) {
		red := c.Teams["red"]
		red.RequestsPerMinute = 3
		c.Teams["red"] = red
	})
	for i := range 4 {
		status, header, _ := g.post(t, paths[0], body("smart", "x", false))
		if want := map[bool]int{true: 200, false: 429}[i < 3]; status != want {
			t.Fatalf("request %d: HTTP %d", i+1, status)
		}
		if i == 3 && header.Get("Retry-After") != "20" {
			t.Fatalf("Retry-After: %q", header.Get("Retry-After"))
		}
	}
}

// Ollama can't fetch images. That must neither fail the request nor count
// against Ollama.
func TestImageTheFirstModelCannotRead(t *testing.T) {
	g := start(t, func(c *config.Config) {
		c.Routes["smart"] = append(c.Routes["ollama"], c.Routes["openai"]...)
	})
	for range 8 {
		code, header, raw := g.post(t, paths[0], `{"model": "smart", "messages": [{"role": "user", "content": [
			{"type": "text", "text": "What is this?"}, {"type": "image_url", "image_url": {"url": "https://example.com/a.png"}}]}]}`)
		if code != http.StatusOK || header.Get("X-Baton-Target") != "openai/m" {
			t.Fatal(code, header, raw)
		}
	}
	if _, header, raw := g.post(t, paths[0], body("smart", "hello", false)); header.Get("X-Baton-Target") != "ollama/m" {
		t.Fatal(header, raw)
	}
}

func TestAllProvidersDown(t *testing.T) {
	g := start(t, nil)
	for _, f := range g.fakes {
		f.Set(fake.Faults{Refuse: 1})
	}
	if status, _, raw := g.post(t, paths[0], body("smart", "x", true)); status != 503 {
		t.Fatalf("HTTP %d %s", status, raw)
	}
	if s := g.spending(t); s.Spent != 0 {
		t.Fatalf("%v booked for nothing", s.Spent)
	}
}

// A fire drill cuts off an answer while it is being written.
func TestFireDrill(t *testing.T) {
	g := start(t, nil)
	g.fakes["openai"].PerToken = 30 * time.Millisecond
	drill := func(method string) {
		req, _ := http.NewRequest(method, g.URL+"/admin/drills/openai", nil)
		req.Header.Set("Authorization", "Bearer admin")
		resp, err := g.Client().Do(req)
		if err != nil || resp.StatusCode != http.StatusNoContent {
			t.Error(resp, err)
		}
	}
	time.AfterFunc(200*time.Millisecond, func() { drill("PUT") })
	_, _, raw := g.post(t, paths[0], body("smart", "burning", true))
	if text, complete := read(paths[0], raw); !complete || text != fake.Answer("burning", length) {
		t.Fatal(raw)
	}
	if n := g.fakes["anthropic"].Bill().Requests; n != 1 {
		t.Fatalf("the second provider was asked %d times", n)
	}
	drill("DELETE")
}

func TestAdminNeedsItsKey(t *testing.T) {
	g := start(t, nil)
	for _, path := range []string{"/admin/state", "/admin/news"} {
		req, _ := http.NewRequest("GET", g.URL+path, nil)
		req.Header.Set("Authorization", "Bearer secret") // a client's key is not enough
		resp, err := g.Client().Do(req)
		if err != nil || resp.StatusCode != 401 {
			t.Fatal(path, resp, err)
		}
	}
}

// Prometheus sees only how a counter grows. One that appears together with the
// first failure would hide it.
func TestCountersBeginAtZero(t *testing.T) {
	g := start(t, func(c *config.Config) {
		c.Teams["counted"] = config.Team{Keys: []config.Key{{Name: "a", SHA256: Hash("counted")}}}
	})
	g.fakes["openai"].Set(fake.Faults{Cut: 1})
	count := func(series string) string {
		resp, err := g.Client().Get(g.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		page, _ := io.ReadAll(resp.Body)
		_, after, _ := strings.Cut(string(page), "\n"+series+" ")
		value, _, _ := strings.Cut(after, "\n")
		return value
	}
	for series, want := range map[string]string{
		`baton_requests_total{result="failed",route="openai",team="counted"}`:      "1",
		`baton_requests_total{result="bad_request",route="openai",team="counted"}`: "0",
		`baton_requests_total{result="answered",route="smart",team="counted"}`:     "0",
	} {
		if got := count(series); got != "0" {
			t.Errorf("%s begins at %q", series, got)
		}
		defer func() {
			if got := count(series); got != want {
				t.Errorf("%s is %q, want %s", series, got, want)
			}
		}()
	}
	req, _ := http.NewRequest("POST", g.URL+"/v1/chat/completions", strings.NewReader(`{"model": "openai", "messages": [{"role": "user", "content": "x"}]}`))
	req.Header.Set("Authorization", "Bearer counted")
	resp, err := g.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}
