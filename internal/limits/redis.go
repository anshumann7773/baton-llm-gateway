package limits

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

//go:embed redis.lua
var source string

var script = redis.NewScript(source)

// ErrGone means that a request was already settled, or outlived its ticket.
var ErrGone = errors.New("the request is already settled")

// Redis keeps the limits for any number of gateways.
type Redis struct {
	client *redis.Client
	prefix string
}

// NewRedis puts all keys under one name in braces, so that they stay together
// on one machine if Redis runs as a cluster.
func NewRedis(client *redis.Client, name string) *Redis {
	return &Redis{client: client, prefix: "{" + name + "}:"}
}

type scopeInput struct {
	Scope
	Period string `json:"period"`
}

func (r *Redis) run(ctx context.Context, action string, input any) ([]string, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return script.Run(ctx, r.client, []string{r.prefix}, action, raw).StringSlice()
}

func (r *Redis) Admit(ctx context.Context, t Ticket) error {
	now := time.Now()
	scopes := make([]scopeInput, len(t.Scopes))
	for i, s := range t.Scopes {
		scopes[i] = scopeInput{Scope: s, Period: s.Period.Label(now)}
	}
	reply, err := r.run(ctx, "admit", map[string]any{
		"id": t.ID, "scopes": scopes, "hold": t.Hold, "tokens": t.Tokens, "lifetime": t.Lifetime.Seconds(),
	})
	if err != nil {
		return err
	}
	if reply[0] == "ok" {
		return nil
	}
	denied, err := readDenial(reply, t.Hold)
	if err != nil {
		return err
	}
	for _, s := range t.Scopes {
		if denied.Reason == OverBudget && s.Name == denied.Scope {
			denied.RetryAfter = s.Period.Left(now)
		}
	}
	return denied
}

func (r *Redis) Extend(ctx context.Context, id string, more money.Nano) error {
	reply, err := r.run(ctx, "extend", map[string]any{"id": id, "more": more})
	if err != nil {
		return err
	}
	switch reply[0] {
	case "ok":
		return nil
	case "gone":
		return ErrGone
	}
	denied, err := readDenial(reply, more)
	if err != nil {
		return err
	}
	return denied
}

func (r *Redis) Settle(ctx context.Context, id string, cost money.Nano, tokens int) (bool, error) {
	reply, err := r.run(ctx, "settle", map[string]any{"id": id, "cost": cost, "tokens": tokens})
	if err != nil {
		return false, err
	}
	return reply[0] == "ok", nil
}

func (r *Redis) Spending(ctx context.Context, s Scope) (Spending, error) {
	reply, err := r.run(ctx, "spending", map[string]any{"name": s.Name, "period": s.Period.Label(time.Now())})
	if err != nil {
		return Spending{}, err
	}
	spent, err1 := strconv.ParseInt(reply[1], 10, 64)
	held, err2 := strconv.ParseInt(reply[2], 10, 64)
	return Spending{Spent: money.Nano(spent), Held: money.Nano(held)}, errors.Join(err1, err2)
}

func readDenial(reply []string, hold money.Nano) (*Denied, error) {
	if len(reply) != 3 {
		return nil, fmt.Errorf("unexpected reply from Redis: %q", reply)
	}
	number, err := strconv.ParseInt(reply[2], 10, 64)
	if err != nil {
		return nil, err
	}
	denied := &Denied{Reason: Reason(reply[0]), Scope: reply[1]}
	if denied.Reason == OverBudget {
		denied.Hold, denied.Left = hold, money.Nano(number)
	} else {
		denied.RetryAfter = time.Duration(number) * time.Millisecond
	}
	return denied, nil
}
