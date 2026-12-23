package limits

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

// Memory keeps the limits of a single gateway. It follows the same rules as
// redis.lua, and both have to pass the same tests.
type Memory struct {
	now func() time.Time

	mu      sync.Mutex
	budgets map[string]*Spending
	buckets map[string]*bucket
	holds   map[string]*hold
}

type bucket struct {
	level float64
	at    time.Time
}

type hold struct {
	Ticket
	budgets []*Spending // of each scope, in the period the request began in
	expires time.Time
}

func NewMemory() *Memory {
	return &Memory{now: time.Now, budgets: map[string]*Spending{}, buckets: map[string]*bucket{}, holds: map[string]*hold{}}
}

func (m *Memory) budget(s Scope) *Spending {
	key := s.Name + ":" + s.Period.Label(m.now())
	if m.budgets[key] == nil {
		m.budgets[key] = &Spending{}
	}
	return m.budgets[key]
}

// bucket returns the bucket after refilling it.
func (m *Memory) bucket(kind Reason, name string, limit int) *bucket {
	key, now := string(kind)+":"+name, m.now()
	b := m.buckets[key]
	if b == nil {
		b = &bucket{level: float64(limit)}
		m.buckets[key] = b
	} else {
		b.level = min(float64(limit), b.level+now.Sub(b.at).Minutes()*float64(limit))
	}
	b.at = now
	return b
}

func (m *Memory) chargeExpired() {
	for id, h := range m.holds {
		if !m.now().Before(h.expires) {
			m.close(id, h.Hold)
		}
	}
}

func (m *Memory) Admit(_ context.Context, t Ticket) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chargeExpired()
	for _, s := range t.Scopes {
		if left := s.Budget - m.budget(s).Spent - m.budget(s).Held; s.Budget > 0 && t.Hold > left {
			return &Denied{Reason: OverBudget, Scope: s.Name, Hold: t.Hold, Left: left, RetryAfter: s.Period.Left(m.now())}
		}
		if err := m.checkRate(OverRequests, s.Name, s.Requests, 1); err != nil {
			return err
		}
		if err := m.checkRate(OverTokens, s.Name, s.Tokens, t.Tokens); err != nil {
			return err
		}
	}
	h := &hold{Ticket: t, expires: m.now().Add(t.Lifetime)}
	for _, s := range t.Scopes {
		b := m.budget(s)
		b.Held += t.Hold
		h.budgets = append(h.budgets, b)
		if s.Requests > 0 {
			m.bucket(OverRequests, s.Name, s.Requests).level--
		}
		if s.Tokens > 0 {
			m.bucket(OverTokens, s.Name, s.Tokens).level -= float64(t.Tokens)
		}
	}
	m.holds[t.ID] = h
	return nil
}

func (m *Memory) checkRate(kind Reason, name string, limit, need int) error {
	if limit == 0 {
		return nil
	}
	missing := float64(min(need, limit)) - m.bucket(kind, name, limit).level
	if missing <= 0 {
		return nil
	}
	wait := math.Ceil(missing * 60 / float64(limit) * 1000)
	return &Denied{Reason: kind, Scope: name, RetryAfter: time.Duration(wait) * time.Millisecond}
}

func (m *Memory) Extend(_ context.Context, id string, more money.Nano) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chargeExpired()
	h := m.holds[id]
	if h == nil {
		return ErrGone
	}
	for i, s := range h.Scopes {
		if left := s.Budget - h.budgets[i].Spent - h.budgets[i].Held; s.Budget > 0 && more > left {
			return &Denied{Reason: OverBudget, Scope: s.Name, Hold: more, Left: left}
		}
	}
	for _, b := range h.budgets {
		b.Held += more
	}
	h.Hold += more
	return nil
}

func (m *Memory) Settle(_ context.Context, id string, cost money.Nano, tokens int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chargeExpired()
	h := m.holds[id]
	if h == nil {
		return false, nil
	}
	m.close(id, cost)
	for _, s := range h.Scopes {
		if s.Tokens > 0 {
			m.bucket(OverTokens, s.Name, s.Tokens).level += float64(h.Tokens - tokens)
		}
	}
	return true, nil
}

func (m *Memory) close(id string, cost money.Nano) {
	h := m.holds[id]
	delete(m.holds, id)
	for _, b := range h.budgets {
		b.Held -= h.Hold
		b.Spent += cost
	}
}

func (m *Memory) Spending(_ context.Context, s Scope) (Spending, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.chargeExpired()
	return *m.budget(s), nil
}
