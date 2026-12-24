// Package fake is a provider without a model. It speaks the APIs of OpenAI,
// Anthropic and Ollama, breaks in the ways real ones do, and writes its own
// bill, so that tests can compare it with what the gateway thinks it spent.
//
// The same question always gets the same answer. That makes it possible to
// check that an answer pieced together from several providers has no letter too
// many or too few.
package fake

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Faults says how a provider misbehaves. The shares are between 0 and 1.
type Faults struct {
	Refuse    float64       `json:"refuse"`     // answers 503
	RateLimit float64       `json:"rate_limit"` // answers 429
	Cut       float64       `json:"cut"`        // drops the connection in the middle
	End       float64       `json:"end"`        // ends the stream in the middle, politely
	Complain  float64       `json:"complain"`   // sends an error in the middle
	Stall     float64       `json:"stall"`      // goes silent in the middle
	Slow      float64       `json:"slow"`       // takes SlowBy longer to begin
	SlowBy    time.Duration `json:"slow_by"`
	Clumsy    float64       `json:"clumsy"` // ignores the request to repeat the last words
}

// Provider is an http.Handler. Mount it anywhere: it looks only at the end of
// the path.
type Provider struct {
	FirstWord time.Duration
	PerToken  time.Duration
	Length    int // of the answers in tokens, at least

	mu     sync.Mutex
	faults Faults
	bill   Bill
}

// Bill is what the provider would charge for.
type Bill struct {
	Requests int `json:"requests"`
	Input    int `json:"input"`
	Output   int `json:"output"`
}

func (p *Provider) Set(f Faults) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.faults = f
}

func (p *Provider) Bill() Bill {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bill
}

func (p *Provider) charge(b Bill) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bill.Requests += b.Requests
	p.bill.Input += b.Input
	p.bill.Output += b.Output
}

type request struct {
	Model               string `json:"model"`
	MaxTokens           int    `json:"max_tokens"`
	MaxCompletionTokens int    `json:"max_completion_tokens"`
	Options             struct {
		NumPredict int `json:"num_predict"`
	} `json:"options"`
	Stream   *bool `json:"stream"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req request
	if err := json.Unmarshal(raw, &req); err != nil || len(req.Messages) == 0 {
		http.Error(w, `{"error":{"type":"invalid_request_error","message":"messages is missing"}}`, http.StatusBadRequest)
		return
	}
	var out dialect
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		out = &openAI{}
	case strings.HasSuffix(r.URL.Path, "/messages"):
		out = &anthropic{}
	case strings.HasSuffix(r.URL.Path, "/api/chat"):
		out = &ollama{}
	default:
		http.NotFound(w, r)
		return
	}
	p.mu.Lock()
	faults := p.faults
	p.mu.Unlock()
	happens := func(share float64) bool { return rand.Float64() < share }
	switch {
	case happens(faults.Refuse):
		http.Error(w, `{"error":{"type":"overloaded_error","message":"overloaded"}}`, http.StatusServiceUnavailable)
		return
	case happens(faults.RateLimit):
		w.Header().Set("Retry-After", "1")
		http.Error(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`, http.StatusTooManyRequests)
		return
	}

	pieces, tool := p.answer(req, happens(faults.Clumsy))
	limit := max(req.MaxTokens, req.MaxCompletionTokens, req.Options.NumPredict)
	finish := "stop"
	if limit > 0 && len(pieces) > limit {
		pieces, finish = pieces[:limit], "length"
	}
	// A token is at least four bytes here, as real ones are on average.
	input := len(raw) / 4
	p.charge(Bill{Requests: 1, Input: input})

	wait := p.FirstWord
	if happens(faults.Slow) {
		wait += faults.SlowBy
	}
	if !sleep(r, wait) {
		return
	}
	stream := req.Stream == nil || *req.Stream
	if !stream {
		p.charge(Bill{Output: len(pieces)})
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out.whole(req.Model, strings.Join(pieces, ""), input, len(pieces), finish))
		return
	}
	w.Header().Set("Content-Type", out.contentType())
	flush := func(lines string) {
		io.WriteString(w, lines)
		w.(http.Flusher).Flush()
	}
	flush(out.begin(req.Model, input))
	breaksAt := -1
	breaks := faults.Cut + faults.End + faults.Complain + faults.Stall
	if happens(breaks) && len(pieces) > 0 {
		breaksAt = rand.IntN(len(pieces))
	}
	for i, piece := range pieces {
		if i == breaksAt {
			switch pick := rand.Float64() * breaks; {
			case pick < faults.Cut:
				panic(http.ErrAbortHandler)
			case pick < faults.Cut+faults.End:
				return
			case pick < faults.Cut+faults.End+faults.Complain:
				flush(out.complaint())
				return
			default:
				<-r.Context().Done()
				return
			}
		}
		if i > 0 && !sleep(r, p.PerToken) {
			return
		}
		p.charge(Bill{Output: 1})
		if tool != "" {
			flush(out.toolPiece(i, tool, piece))
		} else {
			flush(out.piece(piece))
		}
	}
	if tool != "" {
		finish = "tool"
	}
	flush(out.end(input, len(pieces), finish))
}

func sleep(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return r.Context().Err() == nil
	}
	select {
	case <-time.After(d):
		return true
	case <-r.Context().Done():
		return false
	}
}

// answer returns the tokens to send, and the name of a tool if it calls one.
func (p *Provider) answer(req request, clumsy bool) ([]string, string) {
	question := ""
	for _, m := range req.Messages {
		if m.Role == "user" {
			question = text(m.Content)
			break
		}
	}
	last := req.Messages[len(req.Messages)-1]
	if len(req.Tools) > 0 && strings.Contains(question, "tool") {
		return tokens(fmt.Sprintf(`{"question": %q}`, question)), req.Tools[0].Name + req.Tools[0].Function.Name
	}
	full := Answer(question, p.Length)
	content := text(last.Content)
	if last.Role == "assistant" { // begun, to be carried on
		if rest, ok := strings.CutPrefix(full, content); ok {
			return tokens(rest), ""
		}
		return tokens("[this is not how my answer began]"), ""
	}
	if words, ok := strings.CutPrefix(content, "The last words of your answer were:\n\n"); ok {
		words, _, _ = strings.Cut(words, "\n\nThen it was cut off")
		begun := text(req.Messages[len(req.Messages)-2].Content)
		if !strings.HasPrefix(full, begun) || !strings.HasSuffix(begun, words) {
			return tokens("[these are not my words]"), ""
		}
		if clumsy {
			return tokens(full[len(begun):]), ""
		}
		return tokens(full[len(begun)-len(words):]), ""
	}
	return tokens(full), ""
}

// text reads content that is a text or a list of parts.
func text(raw json.RawMessage) string {
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	var parts []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &parts)
	for _, part := range parts {
		plain += part.Text
	}
	return plain
}

// What the fake models know. Any order of these sentences makes sense, more or
// less.
var sentences = strings.Split(`A relay race is run by a team, one runner after the other.
Each of the four runners covers a quarter of the distance.
The runners pass on a baton, and it has to go around the whole track.
A baton is a smooth hollow tube, about 30 centimetres long.
The handover must happen inside a zone of 30 metres.
Whoever drops the baton may pick it up again, but the race is usually lost by then.
In the sprint relay the next runner starts before the baton arrives and doesn't look back.
The incoming runner calls out, and the other one stretches a hand behind.
A good handover happens at full speed, so a team can be faster than its four runners are alone.
Many teams hand over without a word, because they have practised it a hundred times.
The fastest starter often runs first, because only that runner begins from the blocks.
The second and the fourth runner carry the baton in the left hand.
The last runner is called the anchor and is often the fastest of the four.
Over four times 400 metres the runners look back, because the one who arrives is tired.
A handover outside the zone gets the whole team disqualified.
What counts is where the baton is, not where the runner's feet are.
Relays have been part of the Olympic Games since 1908.
The mixed relay, with two women and two men, was added in 2021.
Coaches mark the track with tape, so that a runner knows when to set off.
Four good runners who trust each other often beat four better ones who don't.`, "\n")

// Answer is what every fake provider says to a question. It has about length
// words, up to the end of a sentence.
func Answer(question string, length int) string {
	h := fnv.New64a()
	h.Write([]byte(question))
	random := rand.New(rand.NewPCG(h.Sum64(), 1))
	var said []string
	var order []int
	for words := 0; words < length; {
		if len(order) == 0 {
			order = random.Perm(len(sentences))
		}
		next := sentences[order[0]]
		said, order = append(said, next), order[1:]
		words += len(strings.Fields(next))
	}
	return strings.Join(said, " ")
}

// tokens splits a text before each space, as tokenizers mostly do.
func tokens(text string) []string {
	var out []string
	for text != "" {
		end := strings.IndexByte(text[1:], ' ') + 1
		if end == 0 {
			end = len(text)
		}
		out = append(out, text[:end])
		text = text[end:]
	}
	return out
}
