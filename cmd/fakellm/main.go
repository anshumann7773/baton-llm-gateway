// Fakellm runs three fake providers, and optionally clients that keep a gateway
// busy. It is for trying out and measuring the gateway without paying anyone.
//
//	PUT /control/{provider}  makes a provider misbehave, see fake.Faults
//	GET /control/{provider}  shows its bill
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/fake"
)

func main() {
	listen := flag.String("listen", ":9000", "address to listen on")
	firstWord := flag.Duration("first-word", 300*time.Millisecond, "time before an answer begins")
	perToken := flag.Duration("per-token", 25*time.Millisecond, "time for each token after that")
	length := flag.Int("length", 80, "tokens per answer")
	gateway := flag.String("gateway", "", "address of a gateway to keep busy")
	rate := flag.Float64("rate", 3, "requests per second to the gateway")
	keys := flag.String("keys", "", "keys for the gateway, separated by commas")
	routes := flag.String("routes", "smart,fast", "routes to ask, separated by commas")
	flag.Parse()

	providers := map[string]*fake.Provider{}
	mux := http.NewServeMux()
	for i, name := range []string{"openai", "anthropic", "ollama"} {
		// Not all of them are equally fast.
		p := &fake.Provider{FirstWord: *firstWord * time.Duration(i+2) / 3, PerToken: *perToken * time.Duration(4-i) / 4, Length: *length}
		providers[name] = p
		mux.Handle("POST /"+name+"/", p)
	}
	mux.HandleFunc("PUT /control/{provider}", func(w http.ResponseWriter, r *http.Request) {
		p := providers[r.PathValue("provider")]
		var faults fake.Faults
		if err := json.NewDecoder(r.Body).Decode(&faults); err != nil || p == nil {
			http.Error(w, "unknown provider or unreadable faults", http.StatusBadRequest)
			return
		}
		p.Set(faults)
	})
	mux.HandleFunc("GET /control/{provider}", func(w http.ResponseWriter, r *http.Request) {
		if p := providers[r.PathValue("provider")]; p != nil {
			json.NewEncoder(w).Encode(p.Bill())
		}
	})
	if *gateway != "" {
		go keepBusy(*gateway, strings.Split(*keys, ","), strings.Split(*routes, ","), *rate)
	}
	log.Println("fake providers on", *listen)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

func keepBusy(gateway string, keys, routes []string, rate float64) {
	for n := 0; ; n++ {
		time.Sleep(time.Duration(rand.ExpFloat64() / rate * float64(time.Second)))
		go func() {
			body, _ := json.Marshal(map[string]any{
				"model":    routes[rand.IntN(len(routes))],
				"stream":   true,
				"messages": []any{map[string]any{"role": "user", "content": fmt.Sprintf("Question number %d", n)}},
			})
			req, _ := http.NewRequest("POST", gateway+"/v1/chat/completions", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+keys[rand.IntN(len(keys))])
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return // the gateway may still be starting
			}
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
		}()
	}
}
