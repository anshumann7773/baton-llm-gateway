package provider

import (
	"context"
	"iter"
	"sync"

	"github.com/anshumann7773/baton-llm-gateway/internal/chat"
)

// Drill is a provider that can be made to fail on purpose. A fire drill shows
// that the fallback works before it is needed.
type Drill struct {
	Provider

	mu      sync.Mutex
	down    bool
	running map[*context.CancelCauseFunc]bool
}

func NewDrill(p Provider) *Drill {
	return &Drill{Provider: p, running: map[*context.CancelCauseFunc]bool{}}
}

// SetDown cuts off all answers in progress and refuses new requests, or ends
// the drill.
func (d *Drill) SetDown(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
	if down {
		for cancel := range d.running {
			(*cancel)(&Error{Kind: CutOff, Message: "fire drill"})
		}
	}
}

func (d *Drill) Down() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.down
}

func (d *Drill) Stream(ctx context.Context, model Model, req *chat.Request) iter.Seq2[chat.Event, error] {
	return func(yield func(chat.Event, error) bool) {
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		d.mu.Lock()
		down := d.down
		d.running[&cancel] = true
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.running, &cancel)
		}()
		if down {
			yield(chat.Event{}, &Error{Kind: Unreachable, Message: "fire drill"})
			return
		}
		d.Provider.Stream(ctx, model, req)(yield)
	}
}
