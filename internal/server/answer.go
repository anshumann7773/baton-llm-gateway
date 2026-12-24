package server

import (
	"cmp"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/relay"
)

// format writes an answer in the form a client expects.
type format interface {
	// begin, event and end return the lines of a stream.
	begin(id, model string) string
	event(chat.Event) string
	end(chat.Finish, chat.Usage) string
	ping() string
	// broken ends a stream that can't be completed.
	broken(problem) string

	// whole returns an answer in one piece.
	whole(id, model string, events []chat.Event, finish chat.Finish, usage chat.Usage) any
	problem(problem) any
}

// answer sends one answer to a client, as a stream or in one piece. The status
// line is held back until there is something to say, so that a failure before
// that still gets a proper error code.
type answer struct {
	w      http.ResponseWriter
	format format
	id     string
	route  string
	stream bool
	trace  bool // tell in comments which provider is speaking

	mu     sync.Mutex
	model  string
	events []chat.Event
	begun  bool
	stop   chan struct{}
}

// Clients and proxies in between give up on connections that stay silent.
const pingAfter = 10 * time.Second

func newAnswer(w http.ResponseWriter, f format, id, route string, stream, trace bool) *answer {
	a := &answer{w: w, format: f, id: id, route: route, stream: stream, trace: trace, stop: make(chan struct{})}
	if stream {
		go a.keepAlive()
	}
	return a
}

func (a *answer) keepAlive() {
	ticker := time.NewTicker(pingAfter)
	defer ticker.Stop()
	for {
		select {
		case <-a.stop:
			return
		case <-ticker.C:
			a.mu.Lock()
			select {
			case <-a.stop: // it ended while this was waiting for the lock
			default:
				a.write(a.format.ping)
			}
			a.mu.Unlock()
		}
	}
}

// from is called when another provider begins to speak.
func (a *answer) from(leg *relay.Leg) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.model == "" {
		a.model = leg.Target
		a.w.Header().Set("X-Baton-Target", leg.Target)
	}
	if a.stream && a.trace {
		note, _ := json.Marshal(map[string]any{"target": leg.Target, "continues": leg.Continues})
		a.write(func() string { return ": baton " + string(note) + "\n\n" })
	}
}

func (a *answer) say(event chat.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.stream {
		a.events = append(a.events, event)
		return nil
	}
	return a.write(func() string { return a.format.event(event) })
}

// write sends lines of the stream at once. They are made only after those that
// begin the stream, because they may refer to them. The caller holds the lock.
func (a *answer) write(make func() string) error {
	lines := ""
	if !a.begun {
		a.begun = true
		header := a.w.Header()
		header.Set("Content-Type", "text/event-stream")
		header.Set("Cache-Control", "no-cache")
		header.Set("X-Accel-Buffering", "no")
		// After a ping the stream has begun without a provider.
		lines = a.format.begin(a.id, cmp.Or(a.model, a.route))
	}
	if lines += make(); lines == "" {
		return nil
	}
	if _, err := a.w.Write([]byte(lines)); err != nil {
		return err
	}
	return http.NewResponseController(a.w).Flush()
}

func (a *answer) finish(o relay.Outcome) {
	close(a.stop)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case o.Err != nil && a.begun:
		a.write(func() string { return a.format.broken(explain(o.Err)) })
	case o.Err != nil:
		explain(o.Err).send(a.w, a.format)
	case a.stream:
		a.write(func() string { return a.format.end(o.Finish, o.Answer()) })
	default:
		sendJSON(a.w, http.StatusOK, a.format.whole(a.id, a.model, a.events, o.Finish, o.Answer()))
	}
}

func sendJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func (p problem) send(w http.ResponseWriter, f format) {
	if p.retryAfter > 0 {
		w.Header().Set("Retry-After", seconds(p.retryAfter))
	}
	if p.status == http.StatusPaymentRequired {
		w.Header().Set("X-Should-Retry", "false")
	}
	sendJSON(w, p.status, f.problem(p))
}
