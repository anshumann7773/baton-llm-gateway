package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/fake"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
)

const length = 60

// Short, but not so short that a busy machine fails for being slow.
var quick = Settings{FirstWord: 4 * time.Second, Silence: 3 * time.Second, Total: 30 * time.Second}

// target starts a fake provider and returns it with a target for it.
func target(t testing.TB, kind string) (*fake.Provider, Target) {
	f := &fake.Provider{Length: length}
	server := httptest.NewUnstartedServer(f)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Start()
	t.Cleanup(server.Close)
	p, err := provider.New(kind, server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	return f, Target{Name: kind + "/model", Provider: p, Model: provider.Model{Name: "model", Prefill: kind == "ollama"},
		Prices: money.Prices{Input: 1, Output: 5}.Fill()}
}

func ask(question string) *chat.Request {
	return &chat.Request{MaxTokens: 500, Messages: []chat.Message{{Role: chat.User, Parts: []chat.Part{{Text: question}}}}}
}

type client struct {
	text  strings.Builder
	calls []chat.ToolCall
}

func (c *client) hear(event chat.Event) error {
	c.text.WriteString(event.Text)
	if event.ToolCall != nil {
		c.calls = append(c.calls, *event.ToolCall)
	}
	return nil
}

func run(r *Relay, ctx context.Context, req *chat.Request, targets ...Target) (*client, Outcome) {
	c := &client{}
	return c, r.Run(ctx, Job{Request: req, Targets: targets, Say: c.hear, Watch: func(Moment) {},
		Afford: func(context.Context, money.Nano) error { return nil }})
}

func whole(t *testing.T, question string, c *client, o Outcome) {
	t.Helper()
	if o.Err != nil {
		t.Fatalf("no answer: %v", o.Err)
	}
	if want := fake.Answer(question, length); c.text.String() != want {
		t.Fatalf("the answer has a flaw\n got: %s\nwant: %s", c.text.String(), want)
	}
}

// Every provider hands over to every other one, whatever goes wrong, and the
// client can't tell from the text.
func TestAnswerIsWholeWhateverBreaks(t *testing.T) {
	faults := map[string]fake.Faults{
		"refuses":    {Refuse: 1},
		"rate limit": {RateLimit: 1},
		"cut":        {Cut: 1},
		"end":        {End: 1},
		"complains":  {Complain: 1},
		"stalls":     {Stall: 1},
		"too slow":   {Slow: 1, SlowBy: time.Minute},
	}
	for _, first := range []string{"openai", "anthropic", "ollama"} {
		for _, second := range []string{"openai", "anthropic", "ollama"} {
			for name, fault := range faults {
				t.Run(first+" "+name+", then "+second, func(t *testing.T) {
					t.Parallel()
					bad, a := target(t, first)
					_, b := target(t, second)
					b.Name += " 2"
					a.FirstWord, a.Silence = 200*time.Millisecond, 100*time.Millisecond // it is meant to fail
					bad.Set(fault)
					for i := range 8 { // each time it breaks somewhere else
						t.Run("", func(t *testing.T) {
							t.Parallel()
							question := fmt.Sprint(name, i)
							c, o := run(New(quick), t.Context(), ask(question), a, b)
							whole(t, question, c, o)
							if len(o.Legs) != 2 {
								t.Fatalf("%d legs", len(o.Legs))
							}
						})
					}
				})
			}
		}
	}
}

func TestSeveralHandoversInOneAnswer(t *testing.T) {
	var targets []Target
	for i, kind := range []string{"openai", "anthropic", "ollama", "openai", "anthropic"} {
		f, target := target(t, kind)
		target.Name = fmt.Sprint(target.Name, i)
		if i < 4 {
			f.Set(fake.Faults{Cut: 1})
		}
		targets = append(targets, target)
	}
	for i := range 20 {
		question := fmt.Sprint("question ", i)
		c, o := run(New(quick), t.Context(), ask(question), targets...)
		whole(t, question, c, o)
	}
}

func TestSameProviderAgain(t *testing.T) {
	f, a := target(t, "anthropic")
	f.Set(fake.Faults{Cut: 0.3})
	for i := range 10 {
		question := fmt.Sprint(i)
		c, o := run(New(quick), t.Context(), ask(question), a, a, a, a, a, a, a, a, a, a)
		whole(t, question, c, o)
	}
}

func TestModelThatDoesNotRepeatTheLastWords(t *testing.T) {
	bad, a := target(t, "openai")
	good, b := target(t, "anthropic")
	bad.Set(fake.Faults{Cut: 1})
	good.Set(fake.Faults{Clumsy: 1})
	for i := range 20 {
		question := fmt.Sprint(i)
		c, o := run(New(quick), t.Context(), ask(question), a, b)
		whole(t, question, c, o)
	}
}

// parrot repeats the last words and stops.
type parrot struct{}

func (parrot) Stream(_ context.Context, _ provider.Model, req *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		asked := req.Messages[len(req.Messages)-1].Text()
		words, _, _ := strings.Cut(strings.TrimPrefix(asked, "The last words of your answer were:\n\n"), "\n\nThen it was")
		_ = yield(chat.Event{Text: words}, nil) && yield(chat.Event{Finish: chat.Stop}, nil)
	}
}

func TestSecondModelOnlyRepeats(t *testing.T) {
	_, good := target(t, "openai")
	for text, enough := range map[string]bool{
		"The first runner of the relay hands the baton over to the second runner, who": false,
		"The first runner of the relay hands the baton over to the second runner.":     true,
		"Paris": true,
	} {
		dies := Target{Name: "dies", Provider: cutAfter(text)}
		c, o := run(New(quick), t.Context(), ask("x"), dies, Target{Name: "parrot", Provider: parrot{}}, good)
		if o.Err != nil || (len(o.Legs) == 2) != enough || (c.text.String() == text) != enough {
			t.Errorf("%q became %q after %d legs (%v)", text, c.text.String(), len(o.Legs), o.Err)
		}
		if _, o := run(New(quick), t.Context(), ask("x"), dies, Target{Name: "parrot", Provider: parrot{}}); (o.Err == nil) != enough {
			t.Errorf("%q: %v", text, o.Err)
		}
	}
}

// cutAfter says a text and dies.
type cutAfter string

func (c cutAfter) Stream(context.Context, provider.Model, *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		_ = yield(chat.Event{Text: string(c)}, nil) && yield(chat.Event{}, &provider.Error{Kind: provider.CutOff})
	}
}

func TestToolCallIsWholeOrRepeated(t *testing.T) {
	for _, kind := range []string{"openai", "anthropic", "ollama"} {
		t.Run(kind, func(t *testing.T) {
			bad, a := target(t, kind)
			_, b := target(t, "anthropic")
			b.Name += " 2"
			bad.Set(fake.Faults{Cut: 1})
			req := ask("use the tool with a long question so that it can break anywhere")
			req.Tools = []chat.Tool{{Name: "search", Parameters: []byte(`{"type":"object"}`)}}
			for range 10 {
				c, o := run(New(quick), t.Context(), req, a, b)
				if o.Err != nil || o.Finish != chat.ToolCalls || len(c.calls) != 1 {
					t.Fatalf("%v, finished with %q and %d calls", o.Err, o.Finish, len(c.calls))
				}
				want := `{"question": "use the tool with a long question so that it can break anywhere"}`
				if call := c.calls[0]; call.Name != "search" || call.Arguments != want {
					t.Fatalf("%+v", call)
				}
			}
		})
	}
}

func TestLengthLimitHoldsAcrossHandover(t *testing.T) {
	bad, a := target(t, "openai")
	_, b := target(t, "ollama")
	bad.Set(fake.Faults{Cut: 1})
	req := ask("short")
	req.MaxTokens = 20
	for range 20 {
		c, o := run(New(quick), t.Context(), req, a, b)
		if o.Err != nil || o.Finish != chat.Length || !strings.HasPrefix(fake.Answer("short", length), c.text.String()) {
			t.Fatalf("%v, finished with %q: %s", o.Err, o.Finish, c.text.String())
		}
		if n := len(strings.Fields(c.text.String())); n > 20 {
			t.Fatalf("%d tokens", n)
		}
	}
}

func TestBadRequestIsNotTriedElsewhere(t *testing.T) {
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"type":"invalid_request_error","message":"no such field"}}`, http.StatusBadRequest)
	}))
	defer rejecting.Close()
	p, _ := provider.New("openai", rejecting.URL, "")
	other, b := target(t, "anthropic")
	_, o := run(New(quick), t.Context(), ask("x"), Target{Name: "strict", Provider: p}, b)
	var cause *provider.Error
	if !errors.As(o.Err, &cause) || cause.Kind != provider.BadRequest || cause.Message != "no such field" {
		t.Fatalf("%v", o.Err)
	}
	if other.Bill().Requests != 0 {
		t.Fatal("the other provider was asked too")
	}
}

// says answers every request with the same error.
type says provider.Error

func (s says) Stream(context.Context, provider.Model, *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		err := provider.Error(s)
		yield(chat.Event{}, &err)
	}
}

func TestOnlyThisModelCannot(t *testing.T) {
	_, good := target(t, "openai")
	long := Target{Name: "small", Provider: says{Kind: provider.Unsuited, Message: "prompt is too long"}}
	if _, o := run(New(quick), t.Context(), ask("x"), long, good); o.Err != nil || len(o.Legs) != 2 {
		t.Errorf("a larger model wasn't asked: %v", o.Err)
	}
	busy := Target{Name: "busy", Provider: says{Kind: provider.Overloaded}}
	var cause *provider.Error
	if _, o := run(New(quick), t.Context(), ask("x"), busy, long); !errors.As(o.Err, &cause) || cause.Kind != provider.Overloaded {
		t.Errorf("the client should hear that it can try again, not %v", o.Err)
	}
	// Whoever takes over may be stricter than the one that began.
	dies := Target{Name: "dies", Provider: cutAfter("The first runner hands over to")}
	strict := Target{Name: "strict", Provider: says{Kind: provider.BadRequest}}
	if _, o := run(New(quick), t.Context(), ask("x"), dies, strict, good); o.Err != nil || len(o.Legs) != 3 {
		t.Errorf("%v after %d legs", o.Err, len(o.Legs))
	}
}

// panics says a text and then runs into a mistake in the gateway's own code.
type panics string

func (p panics) Stream(context.Context, provider.Model, *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		if p != "" {
			yield(chat.Event{Text: string(p)}, nil)
		}
		panic("a mistake")
	}
}

func TestMistakeCostsOneCall(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	_, good := target(t, "openai")
	for _, text := range []string{"", "The first runner hands over to"} {
		c, o := run(New(quick), t.Context(), ask("x"), Target{Name: "panics", Provider: panics(text)}, good)
		if o.Err != nil || len(o.Legs) != 2 || !strings.HasPrefix(c.text.String(), text) {
			t.Errorf("%q after %d legs: %v", c.text.String(), len(o.Legs), o.Err)
		}
	}
}

// tooLate says a text and ends its answer just when the time is up.
type tooLate struct{}

func (tooLate) Stream(ctx context.Context, _ provider.Model, _ *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		if yield(chat.Event{Text: "Hello"}, nil) {
			<-ctx.Done()
			yield(chat.Event{Finish: chat.Stop}, nil)
		}
	}
}

// The client may get the end of the answer or an error, but never neither.
func TestEndAtTheLastMoment(t *testing.T) {
	settings := quick
	settings.Total = 5 * time.Millisecond
	for range 100 { // which of the two comes first is a matter of chance
		if _, o := run(New(settings), t.Context(), ask("x"), Target{Name: "late", Provider: tooLate{}}); (o.Err == nil) != (o.Finish != "") {
			t.Fatalf("finished with %q and the error %v", o.Finish, o.Err)
		}
	}
}

func TestClientLeaves(t *testing.T) {
	f, a := target(t, "openai")
	f.PerToken = 10 * time.Millisecond
	other, b := target(t, "anthropic")
	ctx, leave := context.WithCancel(t.Context())
	pieces := 0
	o := New(quick).Run(ctx, Job{Request: ask("x"), Targets: []Target{a, b}, Watch: func(Moment) {},
		Afford: func(context.Context, money.Nano) error { return nil },
		Say: func(chat.Event) error {
			if pieces++; pieces == 5 {
				leave()
			}
			return nil
		}})
	if o.Err == nil {
		t.Fatal("went on without the client")
	}
	if other.Bill().Requests != 0 {
		t.Fatal("asked another provider for a client that had left")
	}
	if billed := o.Usage().Output; billed == 0 || billed > length/2 {
		t.Fatalf("%d tokens counted", billed)
	}
}

func TestNothingIsSentWithoutMoney(t *testing.T) {
	bad, a := target(t, "openai")
	good, b := target(t, "anthropic")
	bad.Set(fake.Faults{Cut: 1})
	broke := errors.New("no money left")
	calls := 0
	c := &client{}
	var asked []money.Nano
	o := New(quick).Run(t.Context(), Job{Request: ask("x"), Targets: []Target{a, b}, Say: c.hear, Watch: func(Moment) {},
		Afford: func(_ context.Context, total money.Nano) error {
			asked = append(asked, total)
			if calls++; calls == 2 {
				return broke
			}
			return nil
		}})
	if !errors.Is(o.Err, broke) || good.Bill().Requests != 0 {
		t.Fatalf("%v, %+v", o.Err, good.Bill())
	}
	if asked[1] <= asked[0]-money.Dollars(500*5/1e6) {
		t.Fatalf("the second leg forgot the first: %v", asked)
	}
}

func TestSlowProviderIsRaced(t *testing.T) {
	t.Parallel()
	slow, a := target(t, "openai")
	_, b := target(t, "anthropic")
	settings := quick
	settings.Hedge = 0.1
	r := New(settings)
	for i := range 30 {
		question := fmt.Sprint(i)
		c, o := run(r, t.Context(), ask(question), a, b)
		whole(t, question, c, o)
	}
	slow.Set(fake.Faults{Slow: 1, SlowBy: 700 * time.Millisecond})
	c, o := run(r, t.Context(), ask("race"), a, b)
	whole(t, "race", c, o)
	if len(o.Legs) != 2 || !o.Legs[1].Hedge || !o.Legs[1].Answers {
		t.Fatalf("%+v", o.Legs)
	}
	raced := 0
	for i := range 15 { // the allowance runs out, so that a slow day can't double the load
		if _, o := run(r, t.Context(), ask(fmt.Sprint("more", i)), a, b); len(o.Legs) > 1 {
			raced++
		}
	}
	if raced > 6 {
		t.Fatalf("%d of 15 were raced with an allowance for about 4", raced)
	}
}

func TestProviderInTroubleGetsARest(t *testing.T) {
	bad, a := target(t, "openai")
	_, b := target(t, "anthropic")
	bad.Set(fake.Faults{Refuse: 1})
	r := New(quick)
	now := time.Now()
	r.health.now = func() time.Time { return now }
	legs := func() int { _, o := run(r, t.Context(), ask("x"), a, b); return len(o.Legs) }
	for range leastFailures {
		if legs() != 2 {
			t.Fatal("skipped too early")
		}
	}
	if legs() != 1 || !r.health.State(a.Name).Resting {
		t.Fatal("still asks the provider in trouble first")
	}
	now = now.Add(firstRest)
	if legs() != 2 || legs() != 1 {
		t.Fatal("after the rest exactly one request should have tried it")
	}
	now = now.Add(firstRest)
	if legs() != 1 {
		t.Fatal("the second rest should be longer")
	}
	bad.Set(fake.Faults{})
	now = now.Add(2 * firstRest)
	_, o := run(r, t.Context(), ask("x"), a, b)
	if len(o.Legs) != 1 || o.Legs[0].Target != a.Name || r.health.State(a.Name).Resting {
		t.Fatal("a provider that recovered should be used again")
	}
}

// A provider that dies while it repeats the last words must leave no trace.
func TestDiesWhileRepeating(t *testing.T) {
	var talk transcript
	talk.add(chat.Event{Text: "The quick brown fox jumps over the lazy dog"})
	s := talk.seam(true, Target{})
	if got := s.join("The quick brown") + s.flush(); got != "" {
		t.Fatalf("got %q", got)
	}
}

// The only word so far is short, and turns up again later by chance.
func TestShortBeginning(t *testing.T) {
	for _, second := range []string{" boat waits. A heron lifts.", "A boat waits. A heron lifts."} {
		var talk transcript
		talk.add(chat.Event{Text: "A"})
		s := talk.seam(true, Target{})
		got := "A"
		for _, letter := range second {
			got += s.join(string(letter))
		}
		if got += s.flush(); got != "A boat waits. A heron lifts." {
			t.Fatalf("got %q", got)
		}
	}
}

func TestSeam(t *testing.T) {
	const said = "The quick brown fox jumps over the lazy dog and runs far away into the wo"
	for name, test := range map[string]struct{ second, want string }{
		"repeats as asked":        {"over the lazy dog and runs far away into the woods.", "ods."},
		"adds a remark":           {"Sure! jumps over the lazy dog and runs far away into the woods.", "ods."},
		"repeats less":            {"far away into the woods.", "ods."},
		"repeats the sentence":    {said + "ods.", "ods."},
		"changes the spaces":      {"over the lazy dog\nand runs **far away into the wo**ods.", "**ods."},
		"just goes on, new word":  {"later, it sleeps.", " later, it sleeps."},
		"just goes on, no letter": {", then stops.", ", then stops."},
		"leaves something out":    {"fox jumps over the lazy dog and runs into the woods.", "ods."},
		"changes the end":         {"fox jumps over the lazy dog and runs far away, fast.", ", fast."},
		"begins the word again":   {"woods, and rests.", "ods, and rests."},
		"says nothing":            {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var talk transcript
			talk.add(chat.Event{Text: said})
			s := talk.seam(true, Target{})
			got := ""
			for i := range len(test.second) {
				got += s.join(test.second[i : i+1])
			}
			if got += s.flush(); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

// A line or a paragraph may end just where the answer was cut.
func TestSpacesAtTheSeam(t *testing.T) {
	for _, test := range []struct{ said, second, want string }{
		{"First, we add the two numbers together.\n\n", "we add the two numbers together.\n\nThen", "Then"},
		{"First, we add the two numbers together.\n", "we add the two numbers together.\n\nThen", "\nThen"},
		{"First, we add the two numbers together.\n\n", "we add the two numbers together. Then", "Then"},
		{"First, we add the two numbers together ", "we add the two numbers together and", "and"},
		{"First, we add the two numbers together", "we add the two numbers together and", " and"},
		{"First, we add the two numbers together", "we add the two numbers together", ""},
		{"It costs $", "$100.", "100."},
		{"接力赛是一项团队", "运动。", "运动。"},
		{"It costs 5", "The price is fair.", " The price is fair."},
	} {
		var talk transcript
		talk.add(chat.Event{Text: test.said})
		s := talk.seam(true, Target{})
		got := ""
		for i := range len(test.second) {
			got += s.join(test.second[i : i+1])
		}
		if got += s.flush(); got != test.want {
			t.Errorf("%q and %q: got %q, want %q", test.said, test.second, got, test.want)
		}
	}
}

var writings = map[string]string{
	"markdown": "**Costs.** The plan has *three* parts:\n\n1. **Rent**, which is $1,200 * 12 = $14,400 a year.\n2. **Food**\n   - bread\n   - milk\n\n---\n\nSo the total is **$20,000**.",
	"code":     "Use this:\n\n```python\ndef __init__(self, *args, **kwargs):\n    self.max_retry_count = args[0] * 2 ** 3\n    for i in range(10):\n        print(i, end=\"\")\n\n\nif __name__ == \"__main__\":\n    main()\n```\n",
	"Hindi":    "भारत की राजधानी नई दिल्ली है। यह शहर यमुना नदी के किनारे बसा है और यहाँ लाखों लोग रहते हैं।",
	"Chinese":  "接力赛是一项团队运动。四名运动员依次跑完各自的赛段,并把接力棒交给下一名队员。交接必须在规定的区域内完成。",
	"emoji":    "Great job! 🎉🎉 You did it 👩‍👩‍👧 and the whole team 🏃‍♀️🏃‍♀️ is proud of you 🥇!",
	"table":    "| Year | Cost |\n|------|------|\n| 2024 |  100 |\n| 2025 |  100 |\n| 2026 |  100 |\n",
}

// If the model does as asked, the parts have to fit exactly, wherever the
// answer was cut.
func TestExactRepeatFitsExactly(t *testing.T) {
	for name, whole := range writings {
		t.Run(name, func(t *testing.T) {
			for cut := range whole {
				if cut == 0 {
					continue
				}
				if got := handOver(whole[:cut], func(anchor string) string { return anchor + whole[cut:] }); got != whole {
					t.Errorf("cut after %q:\n got %q\nwant %q", whole[:cut], got[min(cut, len(got)):], whole[cut:])
				}
			}
		})
	}
}

// Letters of one script often begin with the same byte. If the model leaves the
// path between two of them, the cut must not go through a letter.
func TestCharactersStayWhole(t *testing.T) {
	const said = "यह शहर यमुना नदी के किनारे बसा है"
	want := said + " पास है।"
	got := handOver(said, func(anchor string) string {
		return anchor[:strings.Index(anchor, "बसा")] + "पास है।"
	})
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Whatever a model says instead, what was said stays, and no character is cut in half.
func FuzzSeam(f *testing.F) {
	for _, whole := range writings {
		f.Add(whole[:len(whole)/2], whole[len(whole)/3:])
	}
	f.Fuzz(func(t *testing.T, said, second string) {
		if !utf8.ValidString(said) || !utf8.ValidString(second) || said == "" {
			return
		}
		got := handOver(said, func(string) string { return second })
		if !strings.HasPrefix(got, said) || !utf8.ValidString(got) {
			t.Fatalf("%q", got)
		}
	})
}

// handOver returns the whole answer if a second model gives the rest of it
// letter by letter.
func handOver(said string, second func(anchor string) string) string {
	var talk transcript
	talk.add(chat.Event{Text: said})
	s := talk.seam(true, Target{})
	for _, letter := range second(talk.anchor()) {
		said += s.join(string(letter))
	}
	return said + s.flush()
}
