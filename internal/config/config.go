// Package config reads the gateway's configuration file.
package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

type Config struct {
	Listen         string              `yaml:"listen"`
	Redis          Text                `yaml:"redis"` // empty: limits are kept in memory
	WhenRedisFails string              `yaml:"when_redis_fails"`
	AdminKey       Text                `yaml:"admin_key"`
	Timeouts       Timeouts            `yaml:"timeouts"`
	Hedge          float64             `yaml:"hedge"`
	MaxTokens      MaxTokens           `yaml:"max_tokens"`
	Providers      map[string]Provider `yaml:"providers"`
	Routes         map[string][]Target `yaml:"routes"`
	Teams          map[string]Team     `yaml:"teams"`
}

type Timeouts struct {
	FirstWord time.Duration `yaml:"first_word"`
	Silence   time.Duration `yaml:"silence"`
	Total     time.Duration `yaml:"total"`
}

type MaxTokens struct {
	Default int `yaml:"default"` // for requests that don't set a limit
	Most    int `yaml:"most"`
}

type Provider struct {
	Kind string `yaml:"kind"`
	URL  Text   `yaml:"url"`
	Key  Text   `yaml:"key"`
}

type Target struct {
	Model       string        `yaml:"model"` // provider/model
	Price       *money.Prices `yaml:"price"`
	Prefill     *bool         `yaml:"prefill"` // by default true for Ollama only
	Drop        []string      `yaml:"drop"`
	ImageTokens int           `yaml:"image_tokens"` // the most an image can cost, if the usual limit is wrong
	FirstWord   time.Duration `yaml:"first_word"`
	Silence     time.Duration `yaml:"silence"`
}

// Split takes "provider/model" apart. The model's name may contain slashes too.
func (t Target) Split() (provider, model string) {
	provider, model, _ = strings.Cut(t.Model, "/")
	return provider, model
}

type Limits struct {
	Budget            float64       `yaml:"budget"` // in dollars
	Per               limits.Period `yaml:"per"`
	RequestsPerMinute int           `yaml:"requests_per_minute"`
	TokensPerMinute   int           `yaml:"tokens_per_minute"`
}

func (l Limits) Scope(name string) limits.Scope {
	return limits.Scope{Name: name, Budget: money.Dollars(l.Budget), Period: l.Per,
		Requests: l.RequestsPerMinute, Tokens: l.TokensPerMinute}
}

type Team struct {
	Limits `yaml:",inline"`
	Routes []string `yaml:"routes"` // empty: all of them
	Keys   []Key    `yaml:"keys"`
}

type Key struct {
	Limits `yaml:",inline"`
	Name   string `yaml:"name"`
	SHA256 string `yaml:"sha256"` // of the key, which itself is stored nowhere
}

// Text may refer to environment variables as ${NAME}.
type Text string

var variable = regexp.MustCompile(`\$\{(\w+)\}`)

func (t *Text) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a text is needed here, not a list or a map", node.Line)
	}
	var missing error
	*t = Text(variable.ReplaceAllStringFunc(node.Value, func(match string) string {
		name := match[2 : len(match)-1]
		value, ok := os.LookupEnv(name)
		if !ok {
			missing = errors.Join(missing, fmt.Errorf("line %d: the environment variable %s is not set", node.Line, name))
		}
		return value
	}))
	return missing
}

// Load reads and checks a file. It reports everything that is wrong at once.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{
		Listen:         ":8080",
		WhenRedisFails: "refuse",
		Timeouts:       Timeouts{FirstWord: 30 * time.Second, Silence: 30 * time.Second, Total: 10 * time.Minute},
		MaxTokens:      MaxTokens{Default: 4096, Most: 64000},
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true) // a misspelt limit must not be no limit
	if err := decoder.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("%s:\n%w", path, err)
	}
	return c, nil
}

func (c *Config) check() error {
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf("  "+format, args...)) }

	if c.WhenRedisFails != "refuse" && c.WhenRedisFails != "allow" {
		problem("when_redis_fails must be refuse or allow")
	}
	if c.Hedge < 0 || c.Hedge > 1 {
		problem("hedge is a share of requests, between 0 and 1")
	}
	if c.MaxTokens.Default <= 0 || c.MaxTokens.Most < c.MaxTokens.Default {
		problem("max_tokens needs a default above 0, and a most that is no smaller")
	}
	if c.Timeouts.FirstWord <= 0 || c.Timeouts.Silence <= 0 || c.Timeouts.Total <= 0 {
		problem("every timeout must be above 0")
	}
	if len(c.Routes) == 0 {
		problem("there are no routes")
	}
	for name, p := range c.Providers {
		if p.URL == "" {
			problem("provider %s has no url", name)
		}
		if strings.Contains(name, "/") {
			problem("provider %s: the name can't contain a slash", name)
		}
	}
	for name, targets := range c.Routes {
		if len(targets) == 0 {
			problem("route %s has no models", name)
		}
		for _, t := range targets {
			provider, model := t.Split()
			if _, ok := c.Providers[provider]; !ok || model == "" {
				problem("route %s: %q is not provider/model with a provider from the list", name, t.Model)
			}
			if t.Price != nil && t.Price.Long != nil && (t.Price.Long.Above <= 0 || t.Price.Long.Input < t.Price.Input || t.Price.Long.Output < t.Price.Output) {
				problem("route %s: %s has prices for long requests, which need above, input and output, and can't be lower than the others", name, t.Model)
			}
			if t.Price != nil && t.Price.Negative() {
				problem("route %s: %s has a negative price", name, t.Model)
			}
			if t.Price == nil {
				problem("route %s: %s has no price. For a model that costs nothing write: price: {input: 0, output: 0}", name, t.Model)
			}
		}
	}
	seen := map[string]string{}
	for name, team := range c.Teams {
		checkLimits(team.Limits, "team "+name, problem)
		for _, route := range team.Routes {
			if _, ok := c.Routes[route]; !ok {
				problem("team %s: there is no route %q", name, route)
			}
		}
		names := []string{}
		for _, key := range team.Keys {
			where := fmt.Sprintf("team %s, key %q", name, key.Name)
			checkLimits(key.Limits, where, problem)
			if key.Name == "" || slices.Contains(names, key.Name) {
				problem("%s: every key of a team needs a name of its own", where)
			}
			names = append(names, key.Name)
			if raw, err := hex.DecodeString(key.SHA256); err != nil || len(raw) != 32 {
				problem("%s: sha256 must be 64 hex digits. The command \"baton key\" makes a key and its hash", where)
			}
			hash := strings.ToLower(key.SHA256)
			if other := seen[hash]; other != "" {
				problem("%s has the same key as %s", where, other)
			}
			seen[hash] = where
		}
	}
	return errors.Join(problems...)
}

func checkLimits(l Limits, where string, problem func(string, ...any)) {
	if l.Budget < 0 || l.RequestsPerMinute < 0 || l.TokensPerMinute < 0 {
		problem("%s: limits can't be negative", where)
	}
	known := []limits.Period{limits.Daily, limits.Monthly, limits.Forever}
	if l.Budget > 0 && !slices.Contains(known, l.Per) {
		problem("%s: a budget needs per: day, month or forever", where)
	}
}
