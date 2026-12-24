// Package relay gets one answer out of several providers. It moves on to the
// next provider when one fails, even in the middle of a sentence, and races two
// of them when the first is unusually slow.
package relay

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
)

// Target is one model at one provider.
type Target struct {
	Name     string // "provider/model"
	Provider provider.Provider
	Model    provider.Model
	Prices   money.Prices
	PerImage int // the most tokens an image can cost

	FirstWord time.Duration // instead of the one in Settings, if not zero
	Silence   time.Duration
}

type Settings struct {
	FirstWord time.Duration // how long a provider may take to begin
	Silence   time.Duration // how long it may pause after that
	Total     time.Duration // how long an answer may take in all
	Hedge     float64       // the share of requests that may be raced, such as 0.05
}

// Job is one request to be answered.
type Job struct {
	Request *chat.Request
	Targets []Target // in order of preference

	// Afford is called with the most the job could cost by now, before anything
	// is sent that raises it. An error keeps it from being sent.
	Afford func(context.Context, money.Nano) error

	// Say delivers the answer to the client.
	Say func(chat.Event) error

	// Watch is told about every leg, for logs and metrics. It may be called
	// from two goroutines at once.
	Watch func(Moment)
}

// Moment is something worth knowing about a running job.
type Moment struct {
	Kind MomentKind
	Leg  *Leg
}

type MomentKind string

const (
	LegStarted MomentKind = "started"
	LegSpoke   MomentKind = "spoke"   // the first sign of an answer
	LegAnswers MomentKind = "answers" // what the client hears from now on comes from it
	LegEnded   MomentKind = "ended"
)

// Outcome is what became of a job.
type Outcome struct {
	Finish chat.Finish
	Err    error  // nil if the client got a whole answer
	Legs   []*Leg // every call to a provider, in the order they began
}

func (o Outcome) Cost() (cost money.Nano) {
	for _, leg := range o.Legs {
		cost += leg.Cost
	}
	return cost
}

// Usage is what the providers were asked to do in all, for limits.
func (o Outcome) Usage() (usage chat.Usage) {
	for _, leg := range o.Legs {
		usage = usage.Plus(leg.Usage)
	}
	return usage
}

// Answer is the usage a client expects to see: its own input once, however
// often it was sent, and the output it was given.
func (o Outcome) Answer() (usage chat.Usage) {
	output := 0
	for _, leg := range o.Legs {
		if leg.Answers {
			if usage.AllInput() == 0 {
				usage = leg.Usage
			}
			output += leg.Usage.Output
		}
	}
	usage.Output = output
	return usage
}

// Handovers counts how often a provider took over an answer that another had begun.
func (o Outcome) Handovers() (n int) {
	for _, leg := range o.Legs {
		if leg.Continues && leg.Answers {
			n++
		}
	}
	return n
}

// Relay remembers how the providers are doing from one job to the next.
type Relay struct {
	settings Settings
	health   *Health
	pace     *pace
}

func New(settings Settings) *Relay {
	return &Relay{settings: settings, health: newHealth(), pace: newPace(settings.Hedge)}
}

func (r *Relay) Health() *Health { return r.health }

var errNothingLeft = errors.New("no provider is left to try")

// job is a Job while it runs.
type job struct {
	*Relay
	Job
	said    transcript
	outcome Outcome
	running []*attempt
	ended   money.Nano // the cost of the legs that aren't running any more
}

// Run answers a request. It returns when the answer is complete or no provider
// can go on.
func (r *Relay) Run(ctx context.Context, todo Job) Outcome {
	ctx, cancel := context.WithTimeoutCause(ctx, r.settings.Total,
		&provider.Error{Kind: provider.Slow, Message: "the answer took longer than " + r.settings.Total.String()})
	defer cancel()
	r.pace.newRequest()
	j := &job{Relay: r, Job: todo}
	j.outcome.Finish, j.outcome.Err = j.answer(ctx)
	for _, a := range j.running {
		a.stop("the answer is complete")
	}
	return j.outcome
}

func (j *job) answer(ctx context.Context) (chat.Finish, error) {
	waiting := j.health.sort(j.Targets)
	var failure error
	var failed string
	for ctx.Err() == nil {
		if j.said.toolCalls > 0 {
			// The client has whole tool calls. Another model would make its own
			// on top, so the client is better off running these.
			return chat.ToolCalls, nil
		}
		if j.said.room(j.Request) <= 0 {
			return chat.Length, nil
		}
		waiting = slices.DeleteFunc(waiting, func(t Target) bool { return !j.said.canContinue(j.Request, t) })
		if len(waiting) == 0 {
			if failure == nil {
				failure = errNothingLeft
			}
			return "", failure
		}
		if waiting[0].Name == failed && !pause(ctx, failure) {
			break
		}
		lead, err := j.start(ctx, waiting[0], false)
		if err != nil {
			return "", errors.Join(err, failure)
		}
		waiting = waiting[1:]
		if j.said.empty() {
			lead, waiting = j.race(ctx, lead, waiting)
		}
		finish, err := j.pass(lead)
		if err == nil {
			return finish, nil
		}
		var cause *provider.Error
		if !errors.As(err, &cause) {
			return "", err
		}
		if cause.Kind == provider.BadRequest && !j.said.empty() {
			// Another provider has accepted this request already, so only this
			// one has a problem with it.
			cause.Kind = provider.Unsuited
		}
		if !cause.WorthAnotherTry() {
			return "", err
		}
		// A client can do more with "all providers are busy" than with why the
		// last one didn't suit.
		if failure == nil || cause.Kind != provider.Unsuited {
			failure = err
		}
		failed = lead.leg.Target
	}
	if failure == nil {
		failure = context.Cause(ctx)
	}
	return "", failure
}

// start sends the request, or what is left of it, to a target.
func (j *job) start(ctx context.Context, t Target, hedge bool) (*attempt, error) {
	request := j.said.rest(j.Request, t)
	most := t.Prices.Most(request.MaxInput(t.PerImage), request.MaxTokens, request.LongCache())
	total := j.ended + most
	for _, a := range j.running {
		total += a.most
	}
	if err := j.Afford(ctx, total); err != nil {
		return nil, err
	}
	a := j.launch(ctx, t, request)
	a.most, a.leg.Hedge, a.leg.Continues = most, hedge, !j.said.empty()
	j.running = append(j.running, a)
	j.outcome.Legs = append(j.outcome.Legs, a.leg)
	j.Watch(Moment{LegStarted, a.leg})
	go a.run()
	return a, nil
}

// race waits for the first sign of an answer. If the lead takes longer than it
// nearly always does, the next target starts as well, and the faster one wins.
func (j *job) race(ctx context.Context, lead *attempt, waiting []Target) (*attempt, []Target) {
	delay, known := j.pace.usual(lead.leg.Target)
	if !known || len(waiting) == 0 {
		return lead, waiting
	}
	late := time.NewTimer(delay)
	defer late.Stop()
	select {
	case <-lead.spoke:
		return lead, waiting
	case <-late.C:
	}
	if !j.health.wellEnough(waiting[0].Name) || !j.pace.mayHedge() {
		return lead, waiting
	}
	rival, err := j.start(ctx, waiting[0], true)
	if err != nil {
		return lead, waiting // no money for a race, so just keep waiting
	}
	waiting = waiting[1:]
	winner, loser := lead, rival
	select {
	case <-lead.spoke:
	case <-rival.spoke:
		winner, loser = rival, lead
	}
	if winner.failedEarly() {
		winner, loser = loser, winner
	}
	j.finish(loser, "another provider was faster")
	return winner, waiting
}

// pass hands an attempt's answer on to the client until it ends.
func (j *job) pass(a *attempt) (chat.Finish, error) {
	seam := j.said.seam(a.leg.Continues, a.target)
	before := j.said.text.Len()
	for event := range a.events {
		if !a.leg.Answers {
			a.leg.Answers = true
			j.Watch(Moment{LegAnswers, a.leg})
		}
		if event.Usage != nil || event.Working {
			continue
		}
		if event.Finish != "" {
			j.finish(a, "")
			if err := j.say(chat.Event{Text: seam.flush()}); err != nil {
				return "", err
			}
			if a.leg.Continues && j.said.text.Len() == before && j.said.toolCalls == 0 && j.said.unfinished() {
				return "", &provider.Error{Kind: provider.CutOff, Message: "repeated the last words but didn't go on"}
			}
			return event.Finish, nil
		}
		if event.Text != "" {
			event.Text = seam.join(event.Text)
		} else if err := j.say(chat.Event{Text: seam.flush()}); err != nil {
			return "", err
		}
		if err := j.say(event); err != nil {
			j.finish(a, "the client is gone")
			return "", err
		}
	}
	// What the seam still holds back is dropped. The client hasn't seen it, and
	// it may be half of the repeated words.
	j.finish(a, "")
	return "", a.leg.Err
}

func (j *job) say(event chat.Event) error {
	if event == (chat.Event{}) {
		return nil
	}
	j.said.add(event)
	if err := j.Say(event); err != nil {
		return &provider.Error{Kind: provider.Cancelled, Message: err.Error()}
	}
	return nil
}

// finish waits for an attempt to end, after stopping it if there is a reason to.
func (j *job) finish(a *attempt, reason string) {
	if reason != "" {
		a.stop(reason)
	}
	<-a.done
	j.ended += a.leg.Cost
	j.running = slices.DeleteFunc(j.running, func(b *attempt) bool { return a == b })
}

// pause waits a moment before the same target is tried again. The random part
// keeps many requests from coming back all at once.
func pause(ctx context.Context, failure error) bool {
	wait := 200*time.Millisecond + rand.N(300*time.Millisecond)
	var cause *provider.Error
	if errors.As(failure, &cause) {
		wait = max(wait, cause.RetryAfter)
	}
	select {
	case <-time.After(wait):
		return true
	case <-ctx.Done():
		return false
	}
}
