package relay

import (
	"slices"
	"sync"
	"time"
)

// pace knows how fast each target usually begins, and how many races are
// allowed. Without that allowance a slow day at one provider would double the
// load on the others.
type pace struct {
	mu        sync.Mutex
	share     float64
	allowance float64
	times     map[string][]time.Duration // the last ones, oldest first
}

const (
	paceMemory   = 100
	leastTimes   = 20
	maxAllowance = 10
)

func newPace(share float64) *pace {
	return &pace{share: share, allowance: 1, times: map[string][]time.Duration{}}
}

func (p *pace) newRequest() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.allowance = min(maxAllowance, p.allowance+p.share)
}

func (p *pace) mayHedge() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.share == 0 || p.allowance < 1 {
		return false
	}
	p.allowance--
	return true
}

func (p *pace) record(target string, d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	times := append(p.times[target], d)
	p.times[target] = times[max(0, len(times)-paceMemory):]
}

// usual is the time in which 95 of 100 answers have begun. It is unknown until
// there are enough of them, and when racing is switched off.
func (p *pace) usual(target string) (time.Duration, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	times := p.times[target]
	if p.share == 0 || len(times) < leastTimes {
		return 0, false
	}
	sorted := slices.Sorted(slices.Values(times))
	return sorted[len(sorted)*95/100], true
}
