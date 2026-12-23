package limits

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/anshumann7773/baton-llm-gateway/internal/money"
)

// stores returns every kind of store, so that each test checks all of them.
// Redis is left out if none is running, except where CI demands it.
func stores(t *testing.T) map[string]Store {
	all := map[string]Store{"memory": NewMemory()}
	address := os.Getenv("REDIS_URL")
	if address == "" {
		address = "redis://localhost:6379/9"
	}
	options, err := redis.ParseURL(address)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { client.Close() })
	if err := client.Ping(t.Context()).Err(); err != nil {
		if os.Getenv("REDIS_URL") != "" {
			t.Fatal(err)
		}
		t.Log("no Redis running, testing only the store in memory")
		return all
	}
	name := fmt.Sprintf("test-%d", rand.Uint64())
	all["redis"] = NewRedis(client, name)
	t.Cleanup(func() {
		for _, key := range client.Keys(context.Background(), "{"+name+"}*").Val() {
			client.Del(context.Background(), key)
		}
	})
	return all
}

func forEach(t *testing.T, test func(*testing.T, Store)) {
	for name, store := range stores(t) {
		t.Run(name, func(t *testing.T) { test(t, store) })
	}
}

func ticket(id string, hold money.Nano, scopes ...Scope) Ticket {
	return Ticket{ID: id, Hold: hold, Scopes: scopes, Lifetime: time.Minute}
}

func denial(t *testing.T, err error, reason Reason) *Denied {
	t.Helper()
	var denied *Denied
	if !errors.As(err, &denied) || denied.Reason != reason {
		t.Fatalf("got %v, want a denial because of %s", err, reason)
	}
	return denied
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Many requests race for a small budget, and some of their gateways "crash".
// At no moment may more be spent and set aside than there is.
func TestBudgetIsNeverExceeded(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Budget: 50_000, Period: Forever}
		var mu sync.Mutex
		var spent money.Nano
		var admitted, turnedAway int
		var wg sync.WaitGroup
		for worker := range 40 {
			wg.Go(func() {
				for i := range 25 {
					id := fmt.Sprintf("%d-%d", worker, i)
					hold := money.Nano(100 + rand.IntN(900))
					err := store.Admit(t.Context(), ticket(id, hold, team))
					if err != nil {
						mu.Lock()
						turnedAway++
						mu.Unlock()
						continue
					}
					if more := money.Nano(rand.IntN(300)); store.Extend(t.Context(), id, more) == nil {
						hold += more
					}
					now, err := store.Spending(t.Context(), team)
					if err != nil || now.Spent+now.Held > team.Budget {
						t.Errorf("spent %d and held %d of %d (%v)", now.Spent, now.Held, team.Budget, err)
					}
					cost := money.Nano(rand.Int64N(int64(hold) + 1))
					store.Settle(t.Context(), id, cost, 0)
					mu.Lock()
					spent += cost
					admitted++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		end, err := store.Spending(t.Context(), team)
		ok(t, err)
		if end.Held != 0 || end.Spent != spent || spent > team.Budget {
			t.Fatalf("ended with %+v, but the requests cost %d", end, spent)
		}
		if turnedAway == 0 || admitted == 0 {
			t.Fatalf("%d admitted and %d turned away: the budget was never tight", admitted, turnedAway)
		}
	})
}

func TestDenialTakesNothing(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Budget: 1000, Period: Monthly, Requests: 10}
		key := Scope{Name: "key", Budget: 100, Period: Monthly}
		denied := denial(t, store.Admit(t.Context(), ticket("a", 500, team, key)), OverBudget)
		if denied.Scope != "key" || denied.Left != 100 || denied.RetryAfter <= 0 {
			t.Fatalf("%+v", denied)
		}
		for i := range 10 { // the team still has all of its 10 requests
			ok(t, store.Admit(t.Context(), ticket(fmt.Sprint(i), 10, team, key)))
		}
		denial(t, store.Admit(t.Context(), ticket("b", 0, team, key)), OverRequests)
	})
}

func TestSettleOnlyOnce(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Budget: 1000, Period: Daily}
		ok(t, store.Admit(t.Context(), ticket("a", 900, team)))
		for i := range 3 {
			settled, err := store.Settle(t.Context(), "a", 100, 0)
			ok(t, err)
			if settled != (i == 0) {
				t.Fatalf("attempt %d: settled = %v", i, settled)
			}
		}
		if s, _ := store.Spending(t.Context(), team); s != (Spending{Spent: 100}) {
			t.Fatalf("%+v", s)
		}
		if err := store.Extend(t.Context(), "a", 1); !errors.Is(err, ErrGone) {
			t.Fatalf("a settled request was extended: %v", err)
		}
	})
}

func TestCrashedGatewayIsChargedInFull(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Budget: 1000, Period: Forever}
		lost := ticket("lost", 700, team)
		lost.Lifetime = 50 * time.Millisecond
		ok(t, store.Admit(t.Context(), lost))
		time.Sleep(80 * time.Millisecond)
		if s, _ := store.Spending(t.Context(), team); s != (Spending{Spent: 700}) {
			t.Fatalf("%+v", s)
		}
		if settled, _ := store.Settle(t.Context(), "lost", 1, 0); settled {
			t.Fatal("settled after its lifetime")
		}
	})
}

func TestTokenLimitIsCorrectedAfterwards(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Tokens: 6000} // refills 100 per second
		first := ticket("a", 0, team)
		first.Tokens = 5000
		ok(t, store.Admit(t.Context(), first))
		second := ticket("b", 0, team)
		second.Tokens = 2000
		wait := denial(t, store.Admit(t.Context(), second), OverTokens).RetryAfter
		if wait < 9*time.Second || wait > 10*time.Second {
			t.Fatalf("1000 tokens are missing, but the wait is %v", wait)
		}
		_, err := store.Settle(t.Context(), "a", 0, 100) // it was far smaller than guessed
		ok(t, err)
		ok(t, store.Admit(t.Context(), second))
	})
}

func TestRequestLargerThanTheMinute(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		huge := ticket("a", 0, Scope{Name: "team", Tokens: 1000})
		huge.Tokens = 5000
		ok(t, store.Admit(t.Context(), huge)) // else it could never run
		huge.ID = "b"
		denial(t, store.Admit(t.Context(), huge), OverTokens)
	})
}

func TestLargeAmounts(t *testing.T) {
	forEach(t, func(t *testing.T, store Store) {
		team := Scope{Name: "team", Budget: 2_000_000 * money.Dollar, Period: Forever}
		ok(t, store.Admit(t.Context(), ticket("a", 1_234_567*money.Dollar+1, team)))
		_, err := store.Settle(t.Context(), "a", 1_234_567*money.Dollar+1, 0)
		ok(t, err)
		if s, _ := store.Spending(t.Context(), team); s.Spent != 1_234_567*money.Dollar+1 {
			t.Fatalf("lost some: %d", s.Spent)
		}
	})
}
