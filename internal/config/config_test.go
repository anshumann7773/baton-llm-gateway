package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, text string) (*Config, error) {
	path := filepath.Join(t.TempDir(), "baton.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const good = `
providers:
  local: {kind: ollama, url: "http://${HOST_FOR_TEST}:11434"}
routes:
  small: [{model: local/library/qwen3, price: {input: 0, output: 0}}]
teams:
  red:
    budget: 12.5
    per: month
    keys: [{name: app, sha256: ` + hash + `, requests_per_minute: 5}]
`

func TestGood(t *testing.T) {
	t.Setenv("HOST_FOR_TEST", "box")
	c, err := load(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Providers["local"].URL != "http://box:11434" || c.Timeouts.Total == 0 {
		t.Fatalf("%+v", c)
	}
	if p, m := c.Routes["small"][0].Split(); p != "local" || m != "library/qwen3" {
		t.Fatal(p, m)
	}
	if s := c.Teams["red"].Scope("x"); s.Budget.Dollars() != 12.5 {
		t.Fatalf("%+v", s)
	}
}

func TestExamples(t *testing.T) {
	for _, name := range []string{"REDIS_URL", "FAKELLM", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "BATON_ADMIN_KEY", "OLLAMA_URL"} {
		t.Setenv(name, "x")
	}
	files, _ := filepath.Glob("../../examples/*.yaml")
	if len(files) == 0 {
		t.Fatal("no examples found")
	}
	for _, file := range files {
		if _, err := Load(file); err != nil {
			t.Error(err)
		}
	}
}

func TestMistakes(t *testing.T) {
	t.Setenv("HOST_FOR_TEST", "box")
	for name, test := range map[string]struct{ old, new, want string }{
		"misspelt limit":      {"budget:", "bugdet:", "bugdet"},
		"no period":           {"per: month", "", "per: day, month or forever"},
		"no price":            {", price: {input: 0, output: 0}", "", "has no price"},
		"long is cheaper":     {"output: 0}", "output: 0, long: {above: 5, input: -1}}", "prices for long requests"},
		"long from nowhere":   {"output: 0}", "output: 0, long: {input: 1, output: 1}}", "prices for long requests"},
		"unknown provider":    {"local/library", "cloud/library", "not provider/model"},
		"key in the clear":    {hash, "my-secret-key", "64 hex digits"},
		"variable not set":    {"HOST_FOR_TEST", "NOT_SET_ANYWHERE", "NOT_SET_ANYWHERE is not set"},
		"negative limit":      {"12.5", "-1", "negative"},
		"negative price":      {"input: 0", "input: -3", "negative"},
		"list for a text":     {`url: "http://${HOST_FOR_TEST}:11434"`, "url: [a, b]", "line 3"},
		"same key twice":      {"keys: [", "keys: [{name: other, sha256: " + strings.ToUpper(hash) + "}, ", "the same key as"},
		"route that's absent": {"budget: 12.5", "budget: 12.5\n    routes: [large]", `no route "large"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, strings.Replace(good, test.old, test.new, 1))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want something with %q", err, test.want)
			}
		})
	}
}
