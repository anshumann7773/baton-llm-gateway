// Bench measures what a gateway adds to the time an answer takes, and how many
// answers it can handle.
//
//	bench -url http://localhost:8080/v1 -key secret -model smart -rate 100
//
// With a rate it sends requests at that pace, no matter how long the answers
// take, as real clients do. With -clients instead, that many clients ask again
// as soon as they have an answer, which shows the most the gateway can do.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type result struct {
	firstWord, whole time.Duration
	err              error
}

// Report is printed as JSON.
type Report struct {
	Name      string  `json:"name"`
	PerSecond float64 `json:"answers_per_second"`
	Failed    int     `json:"failed"`
	FirstWord Times   `json:"first_word_ms"`
	Whole     Times   `json:"whole_ms"`
}

type Times struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

var client = &http.Client{Transport: &http.Transport{MaxIdleConns: 4096, MaxIdleConnsPerHost: 4096}}

func main() {
	name := flag.String("name", "", "name in the report")
	url := flag.String("url", "", "address, up to and including /v1")
	key := flag.String("key", "", "key")
	model := flag.String("model", "", "model")
	rate := flag.Float64("rate", 0, "requests per second")
	clients := flag.Int("clients", 0, "clients that ask without a break")
	lasts := flag.Duration("for", 15*time.Second, "how long to measure")
	warmUp := flag.Duration("warm-up", 5*time.Second, "how long to run before that")
	flag.Parse()

	body, _ := json.Marshal(map[string]any{"model": *model, "stream": true, "max_tokens": 200,
		"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("How does a relay race work? ", 20)}}})
	ask := func() result { return ask(*url+"/chat/completions", *key, body) }

	from := time.Now().Add(*warmUp)
	until := from.Add(*lasts)
	var mu sync.Mutex
	var results []result
	keep := func(began time.Time, r result) {
		if began.After(from) && time.Now().Before(until.Add(10*time.Second)) {
			mu.Lock()
			defer mu.Unlock()
			results = append(results, r)
		}
	}
	var wg sync.WaitGroup
	if *rate > 0 {
		next := time.Now()
		for time.Now().Before(until) {
			next = next.Add(time.Duration(rand.ExpFloat64() / *rate * float64(time.Second)))
			time.Sleep(time.Until(next))
			wg.Go(func() { began := time.Now(); keep(began, ask()) })
		}
	} else {
		for range *clients {
			wg.Go(func() {
				for time.Now().Before(until) {
					began := time.Now()
					keep(began, ask())
				}
			})
		}
	}
	wg.Wait()

	report := Report{Name: *name}
	var first, whole []time.Duration
	for _, r := range results {
		if r.err != nil {
			if report.Failed++; report.Failed == 1 {
				fmt.Fprintln(os.Stderr, *name, "first failure:", r.err)
			}
			continue
		}
		first, whole = append(first, r.firstWord), append(whole, r.whole)
	}
	report.PerSecond = float64(len(first)) / lasts.Seconds()
	report.FirstWord, report.Whole = times(first), times(whole)
	json.NewEncoder(os.Stdout).Encode(report)
}

func ask(url, key string, body []byte) result {
	req, _ := http.NewRequest("POST", url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	began := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return result{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return result{err: fmt.Errorf("HTTP %d: %s", resp.StatusCode, text)}
	}
	var r result
	ended := false
	for lines := bufio.NewScanner(resp.Body); lines.Scan(); {
		line := lines.Text()
		if r.firstWord == 0 && strings.Contains(line, `"content":"`) && !strings.Contains(line, `"content":""`) {
			r.firstWord = time.Since(began)
		}
		ended = ended || line == "data: [DONE]"
	}
	r.whole = time.Since(began)
	if !ended || r.firstWord == 0 {
		r.err = fmt.Errorf("the answer is incomplete")
	}
	return r
}

func times(all []time.Duration) Times {
	if len(all) == 0 {
		return Times{}
	}
	slices.Sort(all)
	at := func(share float64) float64 {
		return float64(all[int(share*float64(len(all)-1))].Microseconds()) / 1000
	}
	return Times{P50: at(.5), P95: at(.95), P99: at(.99)}
}
