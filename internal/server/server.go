// Package server is the HTTP side of the gateway.
package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/config"
	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
	"github.com/anshumann7773/baton-llm-gateway/internal/relay"
	"github.com/anshumann7773/baton-llm-gateway/internal/telemetry"
)

const largestBody = 32 << 20

type Server struct {
	config *config.Config
	store  limits.Store
	relay  *relay.Relay
	routes map[string][]relay.Target
	drills map[string]*provider.Drill
	keys   map[string]member // by the hash of the key
	news   *news
}

// member is whoever holds a key.
type member struct {
	team   string
	key    string
	routes []string
	scopes []limits.Scope
}

func New(c *config.Config, store limits.Store) (*Server, error) {
	s := &Server{
		config: c,
		store:  store,
		relay: relay.New(relay.Settings{FirstWord: c.Timeouts.FirstWord, Silence: c.Timeouts.Silence,
			Total: c.Timeouts.Total, Hedge: c.Hedge}),
		routes: map[string][]relay.Target{},
		drills: map[string]*provider.Drill{},
		keys:   map[string]member{},
		news:   newNews(),
	}
	for name, p := range c.Providers {
		made, err := provider.New(p.Kind, string(p.URL), string(p.Key))
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", name, err)
		}
		s.drills[name] = provider.NewDrill(made)
	}
	for route, targets := range c.Routes {
		for _, t := range targets {
			providerName, model := t.Split()
			prefill := c.Providers[providerName].Kind == "ollama"
			if t.Prefill != nil {
				prefill = *t.Prefill
			}
			s.routes[route] = append(s.routes[route], relay.Target{
				Name:      t.Model,
				Provider:  s.drills[providerName],
				Model:     provider.Model{Name: model, Prefill: prefill, Drop: t.Drop},
				Prices:    t.Price.Fill(),
				PerImage:  cmp.Or(t.ImageTokens, mostPerImage[c.Providers[providerName].Kind]),
				FirstWord: t.FirstWord,
				Silence:   t.Silence,
			})
		}
	}
	for name, team := range c.Teams {
		for _, key := range team.Keys {
			s.keys[strings.ToLower(key.SHA256)] = member{
				team:   name,
				key:    key.Name,
				routes: team.Routes,
				scopes: []limits.Scope{team.Scope("team " + name), key.Scope("key " + name + "/" + key.Name)},
			}
		}
	}
	var targets []string
	for _, route := range s.routes {
		for _, t := range route {
			targets = append(targets, t.Name)
		}
	}
	telemetry.Prepare(sortedKeys(c.Teams), sortedKeys(s.routes), targets)
	return s, nil
}

// mostPerImage is how many tokens an image can cost at most, by the kind of
// provider: at OpenAI 30,000 patches of 1.2 tokens, at Anthropic 4,784 tokens.
var mostPerImage = map[string]int{"openai": 36_000, "anthropic": 5_000, "ollama": 5_000}

// Handler returns all pages and endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chatCompletions)
	mux.HandleFunc("POST /v1/messages", s.messages)
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.Handle("GET /metrics", telemetry.Metrics())
	s.addAdmin(mux)
	return mux
}

// CloseConsoles has to be called when the gateway begins to stop.
func (s *Server) CloseConsoles() { s.news.close() }

func (s *Server) chatCompletions(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, chat.ParseOpenAI, func(wish chat.StreamWish) format { return &openAIFormat{usage: wish.Usage} })
}

func (s *Server) messages(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, chat.ParseAnthropic, func(chat.StreamWish) format { return &anthropicFormat{} })
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request,
	parse func([]byte) (*chat.Request, chat.StreamWish, error), newFormat func(chat.StreamWish) format) {

	id := strings.ToLower(rand.Text())
	w.Header().Set("X-Request-Id", id)
	refuse := func(p problem) { p.send(w, newFormat(chat.StreamWish{})) }

	who, ok := s.member(r)
	if !ok {
		refuse(problem{status: http.StatusUnauthorized, code: "authentication_error", message: "this key is not known"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, largestBody))
	if err != nil {
		refuse(problem{status: http.StatusRequestEntityTooLarge, code: "request_too_large", message: "the request is larger than 32 MB or incomplete"})
		return
	}
	req, wish, err := parse(body)
	if err != nil {
		refuse(problem{status: http.StatusBadRequest, code: "invalid_request_error", message: err.Error()})
		return
	}
	targets := s.routes[req.Route]
	if len(targets) == 0 || !who.mayUse(req.Route) {
		refuse(problem{status: http.StatusNotFound, code: "not_found_error", message: fmt.Sprintf("there is no model %q for this key", req.Route)})
		return
	}
	if req.MaxTokens == 0 {
		req.MaxTokens = s.config.MaxTokens.Default
	}
	req.MaxTokens = min(req.MaxTokens, s.config.MaxTokens.Most)

	record := telemetry.Begin(r, id, who.team, who.key, req.Route)
	ledger, err := s.admit(r.Context(), id, who, req, targets)
	if err != nil {
		record.Refused(err)
		s.news.refused(id, who, req.Route, err)
		if !isDenied(err) {
			slog.Error("limits can't be checked", "error", err)
			refuse(problem{status: http.StatusServiceUnavailable, code: "api_error", message: "the limits can't be checked right now", retryAfter: time.Second})
			return
		}
		refuse(explain(err))
		return
	}
	s.news.began(id, who, req.Route)

	out := newAnswer(w, newFormat(wish), id, req.Route, wish.Stream, r.Header.Get("X-Baton-Trace") != "")
	outcome := s.relay.Run(r.Context(), relay.Job{
		Request: req,
		Targets: targets,
		Afford:  ledger.afford,
		Say:     out.say,
		Watch: func(m relay.Moment) {
			if m.Kind == relay.LegAnswers {
				out.from(m.Leg)
			}
			record.Moment(m)
			s.news.moment(id, m)
		},
	})
	// The client gets its last words before the books are closed, because it
	// shouldn't have to wait for them.
	out.finish(outcome)
	ledger.settle(outcome)
	record.End(outcome)
	s.news.ended(id, outcome)
}

func (s *Server) member(r *http.Request) (member, bool) {
	key := r.Header.Get("X-Api-Key")
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		key = bearer
	}
	who, ok := s.keys[Hash(key)]
	return who, ok
}

// Hash is the form in which keys are written into the configuration. The keys
// are random and long, so a fast hash is enough.
func Hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (m member) mayUse(route string) bool {
	return len(m.routes) == 0 || slices.Contains(m.routes, route)
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	who, ok := s.member(r)
	if !ok {
		problem{status: http.StatusUnauthorized, code: "authentication_error", message: "this key is not known"}.send(w, &openAIFormat{})
		return
	}
	list := []any{}
	for _, name := range sortedKeys(s.routes) {
		if who.mayUse(name) {
			list = append(list, map[string]any{"id": name, "object": "model", "owned_by": "baton", "display_name": name, "type": "model"})
		}
	}
	sendJSON(w, http.StatusOK, map[string]any{"object": "list", "data": list, "has_more": false})
}

// ledger keeps the money of one request.
type ledger struct {
	store     limits.Store
	id        string
	held      money.Nano
	unlimited bool // the store is down, and the configuration says to go on
}

// guessedAnswer is how long an answer is taken to be before it is known, to
// keep the token limit from filling up with answers nobody has written yet.
const guessedAnswer = 500

func (s *Server) admit(ctx context.Context, id string, who member, req *chat.Request, targets []relay.Target) (*ledger, error) {
	l := &ledger{store: s.store, id: id}
	for _, t := range targets {
		l.held = max(l.held, t.Prices.Most(req.MaxInput(t.PerImage), req.MaxTokens, req.LongCache()))
	}
	err := s.store.Admit(ctx, limits.Ticket{
		ID:       id,
		Scopes:   who.scopes,
		Hold:     l.held,
		Tokens:   req.GuessInput() + min(req.MaxTokens, guessedAnswer),
		Lifetime: s.config.Timeouts.Total + time.Minute,
	})
	if err != nil && !isDenied(err) && s.config.WhenRedisFails == "allow" {
		slog.Warn("going on without limits", "error", err)
		l.unlimited = true
		return l, nil
	}
	return l, err
}

func isDenied(err error) bool {
	var denied *limits.Denied
	return errors.As(err, &denied)
}

// afford sets more money aside if a further leg could cost more than there is.
func (l *ledger) afford(ctx context.Context, total money.Nano) error {
	if l.unlimited || total <= l.held {
		return nil
	}
	if err := l.store.Extend(ctx, l.id, total-l.held); err != nil {
		return err
	}
	l.held = total
	return nil
}

func (l *ledger) settle(o relay.Outcome) {
	if l.unlimited {
		return
	}
	cost := o.Cost()
	if cost > l.held {
		telemetry.Overrun()
		slog.Error("a request cost more than it possibly could: check the prices", "request", l.id, "cost", cost, "held", l.held)
	}
	// The client may be gone, but the bill has to be paid.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := l.store.Settle(ctx, l.id, cost, o.Usage().Total()); err != nil {
		slog.Error("a request wasn't settled and will be charged in full", "request", l.id, "cost", cost, "error", err)
	}
}
