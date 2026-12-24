package server

import (
	"sync"
	"time"

	"github.com/anshumann7773/baton-llm-gateway/internal/relay"
)

// news tells the console what is happening. Nobody waits for it: a console
// that can't keep up misses something.
type news struct {
	mu        sync.Mutex
	listeners map[chan item]bool
	closed    bool
}

// item is one line of news. It never contains what was asked or answered.
type item struct {
	Kind    string `json:"kind"` // began, refused, a relay.MomentKind, or done
	Request string `json:"request"`
	At      int64  `json:"at"` // milliseconds
	Team    string `json:"team,omitempty"`
	Key     string `json:"key,omitempty"`
	Route   string `json:"route,omitempty"`

	Target    string  `json:"target,omitempty"`
	Hedge     bool    `json:"hedge,omitempty"`
	Continues bool    `json:"continues,omitempty"`
	Took      int64   `json:"took,omitempty"` // milliseconds
	Error     string  `json:"error,omitempty"`
	Input     int     `json:"input,omitempty"`
	Output    int     `json:"output,omitempty"`
	Cost      float64 `json:"cost,omitempty"` // dollars
	Handovers int     `json:"handovers,omitempty"`
}

func newNews() *news { return &news{listeners: map[chan item]bool{}} }

// close ends all consoles, which would keep the gateway from stopping.
func (n *news) close() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	for c := range n.listeners {
		close(c)
		delete(n.listeners, c)
	}
}

func (n *news) listen() (<-chan item, func()) {
	c := make(chan item, 256)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed { // the gateway is stopping
		close(c)
		return c, func() {}
	}
	n.listeners[c] = true
	return c, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.listeners, c)
	}
}

func (n *news) publish(i item) {
	i.At = time.Now().UnixMilli()
	n.mu.Lock()
	defer n.mu.Unlock()
	for c := range n.listeners {
		select {
		case c <- i:
		default:
		}
	}
}

func (n *news) began(id string, who member, route string) {
	n.publish(item{Kind: "began", Request: id, Team: who.team, Key: who.key, Route: route})
}

func (n *news) refused(id string, who member, route string, err error) {
	n.publish(item{Kind: "refused", Request: id, Team: who.team, Key: who.key, Route: route, Error: err.Error()})
}

func (n *news) moment(id string, m relay.Moment) {
	i := item{Kind: string(m.Kind), Request: id, Target: m.Leg.Target, Hedge: m.Leg.Hedge, Continues: m.Leg.Continues}
	switch m.Kind {
	case relay.LegSpoke:
		i.Took = m.Leg.Spoke.Milliseconds()
	case relay.LegEnded:
		i.Took = m.Leg.Took.Milliseconds()
		i.Error = errorText(m.Leg.Err)
		i.Input, i.Output, i.Cost = m.Leg.Usage.AllInput(), m.Leg.Usage.Output, m.Leg.Cost.Dollars()
	}
	n.publish(i)
}

func (n *news) ended(id string, o relay.Outcome) {
	usage := o.Usage()
	n.publish(item{Kind: "done", Request: id, Error: errorText(o.Err), Input: usage.AllInput(), Output: usage.Output,
		Cost: o.Cost().Dollars(), Handovers: o.Handovers()})
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
