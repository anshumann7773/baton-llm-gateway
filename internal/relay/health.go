package relay

import (
	"cmp"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
)

const (
	memoryOf      = 20 // the last calls that count
	leastFailures = 5
	firstRest     = 5 * time.Second
	longestRest   = 2 * time.Minute
)

// Health is a circuit breaker for each target. A target that fails half of its
// calls gets a rest, so that requests don't lose time on it. After the rest one
// request tries it: if that fails too, the next rest is twice as long.
type Health struct {
	mu      sync.Mutex
	now     func() time.Time
	targets map[string]*condition
}

type condition struct {
	recent   []bool // true for each failure
	rest     time.Duration
	until    time.Time
	trying   time.Time // when the one request after a rest was let through
	lastFail string
}

// State of a target, as shown to people.
type State struct {
	Resting   bool    `json:"resting"`
	For       float64 `json:"for"` // seconds
	Failures  int     `json:"failures"`
	Calls     int     `json:"calls"` // the last ones, of which some failed
	LastError string  `json:"last_error,omitempty"`
}

func newHealth() *Health { return &Health{now: time.Now, targets: map[string]*condition{}} }

func (h *Health) condition(target string) *condition {
	c := h.targets[target]
	if c == nil {
		c = &condition{}
		h.targets[target] = c
	}
	return c
}

// available also takes the single place for a trial after a rest.
func (h *Health) available(c *condition) bool {
	if c.rest == 0 {
		return true
	}
	now := h.now()
	if now.Before(c.until) || now.Sub(c.trying) < firstRest {
		return false
	}
	c.trying = now
	return true
}

// sort puts targets that are resting last. They stay in the list: if all others
// fail, a provider in trouble is better than none.
func (h *Health) sort(targets []Target) []Target {
	h.mu.Lock()
	defer h.mu.Unlock()
	resting := map[string]int{}
	for _, t := range targets {
		if _, seen := resting[t.Name]; seen {
			continue
		}
		resting[t.Name] = 0
		if !h.available(h.condition(t.Name)) {
			resting[t.Name] = 1
		}
	}
	sorted := slices.Clone(targets)
	slices.SortStableFunc(sorted, func(a, b Target) int { return cmp.Compare(resting[a.Name], resting[b.Name]) })
	return sorted
}

func (h *Health) wellEnough(target string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.condition(target).rest == 0
}

func (h *Health) record(target string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.condition(target)
	var cause *provider.Error
	if errors.As(err, &cause) && (!cause.WorthAnotherTry() || cause.Kind == provider.Unsuited) {
		return // says nothing about the provider
	}
	c.recent = append(c.recent, err != nil)
	if len(c.recent) > memoryOf {
		c.recent = c.recent[1:]
	}
	if err == nil {
		if c.rest > 0 { // it is back
			*c = condition{}
		}
		return
	}
	c.lastFail = err.Error()
	asked := time.Duration(0)
	if cause != nil {
		asked = cause.RetryAfter
	}
	failures := c.failures()
	switch {
	case h.now().Before(c.until):
		// It is resting already. This was a request that had begun before.
	case c.rest > 0:
		c.rest = min(2*c.rest, longestRest)
		c.until = h.now().Add(max(c.rest, asked))
	case asked > 0 || failures >= leastFailures && 2*failures >= len(c.recent):
		c.rest = firstRest
		c.until = h.now().Add(max(c.rest, asked))
	}
}

func (c *condition) failures() (n int) {
	for _, failed := range c.recent {
		if failed {
			n++
		}
	}
	return n
}

func (h *Health) State(target string) State {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.condition(target)
	return State{
		Resting:   c.rest > 0,
		For:       max(0, c.until.Sub(h.now()).Seconds()),
		Failures:  c.failures(),
		Calls:     len(c.recent),
		LastError: c.lastFail,
	}
}
