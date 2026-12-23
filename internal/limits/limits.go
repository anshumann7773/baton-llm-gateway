// Package limits decides whether a request may run, and keeps count of what it
// cost.
//
// A budget holds under any number of requests at once because the most a
// request can cost is set aside before it starts. Checking what has been spent
// so far is not enough: a hundred requests can all see the last cent.
package limits

import (
	"context"
	"fmt"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

// Scope is something with limits of its own: a team, or one key of a team.
// Zero means no limit.
type Scope struct {
	Name     string     `json:"name"`
	Budget   money.Nano `json:"budget"`
	Period   Period     `json:"-"`
	Requests int        `json:"requests"` // per minute
	Tokens   int        `json:"tokens"`   // per minute
}

// Period is how often a budget starts again.
type Period string

const (
	Daily   Period = "day"
	Monthly Period = "month"
	Forever Period = "forever"
)

// Label names the period that a moment falls into, in UTC.
func (p Period) Label(at time.Time) string {
	switch p {
	case Daily:
		return at.UTC().Format("2006-01-02")
	case Monthly:
		return at.UTC().Format("2006-01")
	}
	return "all"
}

// Left is the time until the budget starts again, or zero if it never does.
func (p Period) Left(at time.Time) time.Duration {
	at = at.UTC()
	switch p {
	case Daily:
		return time.Date(at.Year(), at.Month(), at.Day()+1, 0, 0, 0, 0, time.UTC).Sub(at)
	case Monthly:
		return time.Date(at.Year(), at.Month()+1, 1, 0, 0, 0, 0, time.UTC).Sub(at)
	}
	return 0
}

// Ticket asks for one request to be let in.
type Ticket struct {
	ID     string
	Scopes []Scope
	Hold   money.Nano // the most it can cost
	Tokens int        // a guess, corrected when the request is settled

	// Lifetime is how long the money stays set aside if nobody settles the
	// request, because the gateway crashed. Then all of it counts as spent.
	Lifetime time.Duration
}

type Reason string

const (
	OverBudget   Reason = "budget"
	OverRequests Reason = "requests"
	OverTokens   Reason = "tokens"
)

// Denied is the error for a request that isn't let in.
type Denied struct {
	Reason     Reason
	Scope      string
	RetryAfter time.Duration
	Hold       money.Nano // for budgets: what the request needed
	Left       money.Nano // for budgets: what there was
}

func (d *Denied) Error() string {
	switch d.Reason {
	case OverBudget:
		return fmt.Sprintf("the budget of %s has %s left, and this request could cost up to %s", d.Scope, d.Left, d.Hold)
	case OverRequests:
		return fmt.Sprintf("%s has made too many requests in the last minute", d.Scope)
	}
	return fmt.Sprintf("%s has used too many tokens in the last minute", d.Scope)
}

// Spending is the state of a budget.
type Spending struct {
	Spent money.Nano `json:"spent"`
	Held  money.Nano `json:"held"`
}

type Store interface {
	// Admit checks every limit of every scope at once and either takes what the
	// request needs from all of them, or takes nothing and returns a *Denied.
	Admit(ctx context.Context, t Ticket) error

	// Extend sets more money aside for a request that is already running.
	Extend(ctx context.Context, id string, more money.Nano) error

	// Settle replaces the money set aside by the real cost. Settling twice, or
	// after the lifetime, changes nothing and returns false.
	Settle(ctx context.Context, id string, cost money.Nano, tokens int) (bool, error)

	Spending(ctx context.Context, s Scope) (Spending, error)
}
