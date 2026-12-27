package controller

import (
	"fmt"
	"slices"
	"time"
)

const (
	// The bounds of how often a router checks in with the store: it publishes
	// its heartbeat and reads everybody's.
	minInterval = time.Second
	maxInterval = 4 * time.Second
	// defaultInterval is for stores without a limit.
	defaultInterval = 2 * time.Second
	// maxUtilization is how much of the store's capacity to use normally. The
	// rest is for everything that happens in addition.
	maxUtilization = 0.75
	// deadAfterBeats is how many heartbeats a router may miss.
	deadAfterBeats = 5

	// After losing contact with a router, we check in more often for hurryFor,
	// to agree with the others quickly. If it stays away, that is of no more use.
	// A connection that comes and goes mustn't keep us hurrying, so there is a
	// break of hurryBreak before the next time.
	hurryFactor = 4
	hurryFor    = 10 * time.Second
	hurryBreak  = time.Minute

	maxCallTimeout = 3 * time.Second
)

// pacer decides how often to check in with the store.
type pacer struct {
	// capacity is how many check-ins per second the store can take from all
	// routers together, or zero if there is no limit.
	capacity float64

	interval time.Duration
	// tight is whether the normal pace already uses more than it should.
	tight bool

	lost       []string // as of the last wait
	hurryUntil time.Time
}

func newPacer() pacer { return pacer{interval: defaultInterval} }

// adapt chooses the interval for a number of live routers. It returns an error
// if the store's capacity is too small for them.
func (p *pacer) adapt(routers int) error {
	budget := p.capacity * maxUtilization
	if p.capacity == 0 {
		p.interval = defaultInterval
	} else {
		interval := time.Duration(float64(routers) / budget * float64(time.Second))
		p.interval = min(max(interval, minInterval), maxInterval).Round(time.Millisecond)
	}
	rate := float64(routers) / p.interval.Seconds()
	p.tight = p.capacity > 0 && rate > budget*1.01 // the interval is rounded
	if p.tight {
		return fmt.Errorf("%d routers check in %.2g times per second, which should be at most %.2g", routers, rate, budget)
	}
	return nil
}

// wait returns how long to wait until the next check-in, given which routers
// don't answer pings.
func (p *pacer) wait(lost []string, now time.Time) time.Duration {
	isNew := slices.ContainsFunc(lost, func(id string) bool { return !slices.Contains(p.lost, id) })
	p.lost = lost
	if isNew && !now.Before(p.hurryUntil.Add(hurryBreak)) {
		p.hurryUntil = now.Add(hurryFor)
	}
	if len(lost) > 0 && now.Before(p.hurryUntil) && !p.tight {
		return p.hurried()
	}
	return p.interval
}

func (p *pacer) hurried() time.Duration { return p.interval / hurryFactor }

// callTimeout bounds each call made in a tick. A tick makes up to three before
// the others hear from us, and must not take so long that they think we are
// dead.
func (p *pacer) callTimeout() time.Duration {
	return min(deadAfter(p.interval)*3/10, maxCallTimeout)
}

// deadAfter is how long the heartbeat of a router may be missing that sends one
// every interval.
func deadAfter(interval time.Duration) time.Duration { return deadAfterBeats * interval }
