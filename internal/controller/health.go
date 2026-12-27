package controller

import (
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
)

// failbackAfter is how long a router must have been healthy before it takes its
// own zone back from a working stand-in, so that a router that keeps failing
// doesn't cause an interruption each time.
const failbackAfter = 30 * time.Second

// readiness tracks whether this router may take the lead.
type readiness struct {
	onlineSince time.Time
	readySince  time.Time
	// fenced is set when another router replaced us although we thought we were
	// fine. We may have lost the control plane without having noticed.
	fenced bool
}

// update returns whether this router is ready. online is whether tailscaled
// says that it is connected, and current whether that is certain.
func (r *readiness) update(online, current bool, now time.Time) bool {
	if !online {
		r.onlineSince, r.readySince = time.Time{}, time.Time{}
		return false
	}
	if r.onlineSince.IsZero() {
		r.onlineSince = now
	}
	if current {
		r.fenced = false
	}
	// If we started after tailscaled connected, there may be nothing to hear
	// from the control plane for a long time. What it said before is good
	// enough once it has been connected for a while.
	ready := current || !r.fenced && now.Sub(r.onlineSince) >= failbackAfter
	if !ready {
		r.readySince = time.Time{}
	} else if r.readySince.IsZero() {
		r.readySince = now
	}
	return ready
}

// restart makes the time until this router has settled start again.
func (r *readiness) restart() { r.readySince = time.Time{} }

// fence keeps this router from being ready until its state is certain.
func (r *readiness) fence() {
	r.fenced = true
	r.restart()
}

// settled reports whether a ready router has been so for long enough to replace
// one that works.
func (r *readiness) settled(now time.Time) bool { return now.Sub(r.readySince) >= failbackAfter }

// heartbeats tells by our own clock which other routers are alive.
type heartbeats struct {
	seen     map[string]beat // by member ID
	lastLook time.Time
}

type beat struct {
	value int64
	at    time.Time // when we first saw it
}

func newHeartbeats() *heartbeats { return &heartbeats{seen: map[string]beat{}} }

// alive returns the members other than self whose heartbeat is recent. interval
// is how often we look.
func (h *heartbeats) alive(members []cluster.Member, self string, interval time.Duration, now time.Time) []cluster.Member {
	sinceLook := now.Sub(h.lastLook)
	h.lastLook = now

	var alive []cluster.Member
	for _, m := range members {
		if m.ID == self {
			continue
		}
		// Routers may differ in their pace for a while. Neither one that sends
		// less often than we look, nor one that sends more often, is dead.
		theirs := m.Interval
		if theirs == 0 {
			theirs = defaultInterval // it runs a version that doesn't say
		}
		limit := deadAfter(max(theirs, interval))
		// If we haven't looked for a while, old heartbeats are our fault.
		blind := sinceLook > limit/2
		if last, ok := h.seen[m.ID]; blind || !ok || last.value != m.Beat {
			h.seen[m.ID] = beat{m.Beat, now}
		}
		if now.Sub(h.seen[m.ID].at) < limit {
			alive = append(alive, m)
		}
	}
	return alive
}
