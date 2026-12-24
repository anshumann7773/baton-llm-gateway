package relay

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
	"github.com/anshumann7773/baton-llm-gateway/internal/money"
	"github.com/anshumann7773/baton-llm-gateway/internal/provider"
)

// Leg is one call to a provider. Its results are complete once it has ended.
type Leg struct {
	Target    string
	Began     time.Time
	Hedge     bool // started because another one was slow
	Continues bool // carries on from an answer another provider began
	Answers   bool // the client got to hear it

	Spoke   time.Duration // until the first sign of an answer, zero if none came
	Took    time.Duration
	Err     error
	Usage   chat.Usage
	Guessed bool // the provider died before it said how many tokens it used
	Cost    money.Nano
}

// attempt runs a leg in a goroutine of its own.
type attempt struct {
	job     *job
	target  Target
	request *chat.Request
	leg     *Leg
	most    money.Nano

	ctx    context.Context
	cancel context.CancelCauseFunc
	events chan chat.Event
	spoke  chan struct{} // closed at the first event, or at the end if none came
	done   chan struct{}
}

func (j *job) launch(ctx context.Context, t Target, request *chat.Request) *attempt {
	a := &attempt{
		job:     j,
		target:  t,
		request: request,
		leg:     &Leg{Target: t.Name, Began: time.Now()},
		events:  make(chan chat.Event, 16),
		spoke:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	a.ctx, a.cancel = context.WithCancelCause(ctx)
	return a
}

func (a *attempt) stop(reason string) {
	a.cancel(&provider.Error{Kind: provider.Cancelled, Message: reason})
	<-a.done
}

// failedEarly tells whether an attempt ended without a sign of an answer. It
// may be called only once spoke is closed.
func (a *attempt) failedEarly() bool { return a.leg.Spoke == 0 }

func (a *attempt) run() {
	defer close(a.done)
	defer close(a.events)
	defer a.cancel(nil)
	firstWord := cmp.Or(a.target.FirstWord, a.job.settings.FirstWord)
	silence := cmp.Or(a.target.Silence, a.job.settings.Silence)
	leg := a.leg

	// The watchdog looks only at the provider. It rests while the client is
	// slow to take what has arrived.
	limit := &provider.Error{Kind: provider.Slow, Message: "nothing came within " + firstWord.String()}
	watchdog := time.AfterFunc(firstWord, func() { a.cancel(limit) })
	silent := &provider.Error{Kind: provider.Stalled, Message: "silent for " + silence.String()}

	pieces, bytes, counted := 0, 0, false
	for event, err := range a.stream() {
		watchdog.Stop()
		if err != nil {
			leg.Err = err
			break
		}
		if leg.Spoke == 0 {
			leg.Spoke = max(1, time.Since(leg.Began))
			a.job.pace.record(leg.Target, leg.Spoke)
			close(a.spoke)
			a.job.Watch(Moment{LegSpoke, leg})
			watchdog = time.AfterFunc(silence, func() { a.cancel(silent) })
			watchdog.Stop()
		}
		switch {
		case event.Usage != nil:
			leg.Usage = *event.Usage
		case event.Text != "" || event.Working:
			pieces++
			bytes += len(event.Text)
		}
		select {
		case a.events <- event:
		case <-a.ctx.Done():
			leg.Err = context.Cause(a.ctx)
		}
		if event.Finish != "" {
			counted = leg.Usage.Total() > 0
			leg.Err = nil
			break
		}
		if leg.Err != nil {
			break
		}
		watchdog.Reset(silence)
	}
	watchdog.Stop()

	leg.Took = time.Since(leg.Began)
	if !counted && !(leg.Spoke == 0 && unbilled(leg.Err)) {
		leg.Guessed = true
		if leg.Usage.AllInput() == 0 {
			leg.Usage.Input = a.request.GuessInput()
		}
		leg.Usage.Output = max(leg.Usage.Output, chat.GuessOutput(pieces, bytes))
	}
	leg.Cost = a.target.Prices.Cost(leg.Usage)
	a.job.health.record(leg.Target, leg.Err)
	if leg.Spoke == 0 {
		close(a.spoke)
	}
	a.job.Watch(Moment{LegEnded, leg})
}

// stream is the provider's answer. A mistake in the code that reads it costs
// this one call. Without the recover it would end the whole gateway, with
// everyone's answers.
func (a *attempt) stream() iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		listening := true
		defer func() {
			if trouble := recover(); trouble != nil {
				slog.Error("a provider's answer made the gateway stumble", "target", a.target.Name, "panic", trouble, "stack", string(debug.Stack()))
				if listening {
					yield(chat.Event{}, &provider.Error{Kind: provider.CutOff, Message: "the answer couldn't be read"})
				}
			}
		}()
		a.target.Provider.Stream(a.ctx, a.target.Model, a.request)(func(event chat.Event, err error) bool {
			listening = false // also while the event is dealt with
			listening = yield(event, err)
			return listening
		})
	}
}

func unbilled(err error) bool {
	var cause *provider.Error
	return errors.As(err, &cause) && cause.Unbilled()
}
