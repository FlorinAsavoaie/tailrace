package controller

import (
	"time"
)

const (
	// defaultInterval is how often a router checks in with the store: it
	// publishes its heartbeat and reads everybody's.
	defaultInterval = 2 * time.Second
	// deadAfterBeats is how many heartbeats a router may miss.
	deadAfterBeats = 5

	// hurryFactor is how much more often to check in while handing over.
	hurryFactor = 4

	maxCallTimeout = 3 * time.Second
)

// pacer decides how often to check in with the store.
type pacer struct {
	interval time.Duration
}

func newPacer() pacer { return pacer{interval: defaultInterval} }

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
