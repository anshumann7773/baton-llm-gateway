package server

import (
	"cmp"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/anshumann7773/baton-llm-gateway/internal/limits"
	"github.com/anshumann7773/baton-llm-gateway/internal/relay"
)

//go:embed console
var consoleFiles embed.FS

// addAdmin adds the console and what it needs. Without an admin key in the
// configuration there is none of it.
func (s *Server) addAdmin(mux *http.ServeMux) {
	if s.config.AdminKey == "" {
		return
	}
	files, _ := fs.Sub(consoleFiles, "console")
	mux.Handle("GET /console/", http.StripPrefix("/console/", http.FileServerFS(files)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/console/", http.StatusFound)
	})
	mux.HandleFunc("GET /admin/state", s.onlyAdmin(s.state))
	mux.HandleFunc("GET /admin/news", s.onlyAdmin(s.follow))
	mux.HandleFunc("PUT /admin/drills/{provider}", s.onlyAdmin(s.drill(true)))
	mux.HandleFunc("DELETE /admin/drills/{provider}", s.onlyAdmin(s.drill(false)))
}

func (s *Server) onlyAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Comparing hashes keeps the time from telling how much of a guess was right.
		if subtle.ConstantTimeCompare([]byte(Hash(key)), []byte(Hash(string(s.config.AdminKey)))) != 1 {
			problem{status: http.StatusUnauthorized, code: "authentication_error", message: "this needs the admin key"}.send(w, &openAIFormat{})
			return
		}
		next(w, r)
	}
}

type targetState struct {
	Name   string  `json:"name"`
	Input  float64 `json:"input"` // dollars per million tokens
	Output float64 `json:"output"`
	relay.State
}

type budgetState struct {
	Scope  string        `json:"scope"`
	Budget float64       `json:"budget"` // dollars, zero for none
	Per    limits.Period `json:"per,omitempty"`
	Spent  float64       `json:"spent"`
	Held   float64       `json:"held"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	routes := map[string][]string{}
	targets := map[string]targetState{}
	for route, list := range s.routes {
		for _, t := range list {
			routes[route] = append(routes[route], t.Name)
			targets[t.Name] = targetState{Name: t.Name, Input: t.Prices.Input, Output: t.Prices.Output, State: s.relay.Health().State(t.Name)}
		}
	}
	drills := map[string]bool{}
	for name, d := range s.drills {
		drills[name] = d.Down()
	}
	budgets := []budgetState{}
	for _, name := range sortedKeys(s.config.Teams) {
		scope := s.config.Teams[name].Scope("team " + name)
		spending, err := s.store.Spending(r.Context(), scope)
		if err != nil {
			problem{status: http.StatusServiceUnavailable, code: "api_error", message: "Redis can't be reached"}.send(w, &openAIFormat{})
			return
		}
		budgets = append(budgets, budgetState{Scope: name, Budget: scope.Budget.Dollars(), Per: scope.Period,
			Spent: spending.Spent.Dollars(), Held: spending.Held.Dollars()})
	}
	sendJSON(w, http.StatusOK, map[string]any{"routes": routes, "drills": drills, "teams": budgets,
		"targets": slices.SortedFunc(maps.Values(targets), func(a, b targetState) int { return cmp.Compare(a.Name, b.Name) })})
}

// follow streams the news until the console is closed.
func (s *Server) follow(w http.ResponseWriter, r *http.Request) {
	items, stop := s.news.listen()
	defer stop()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher := http.NewResponseController(w)
	flusher.Flush()
	for {
		select {
		case i, open := <-items:
			if !open {
				return
			}
			raw, _ := json.Marshal(i)
			if _, err := w.Write([]byte("data: " + string(raw) + "\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) drill(down bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d := s.drills[r.PathValue("provider")]
		if d == nil {
			http.NotFound(w, r)
			return
		}
		d.SetDown(down)
		w.WriteHeader(http.StatusNoContent)
	}
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
