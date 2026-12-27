// Package reach finds out which other routers can be reached through Tailscale.
package reach

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

const (
	pingInterval = time.Second
	pingTimeout  = time.Second
	// pingMisses is how many pings in a row must fail.
	pingMisses = 3
)

// Tracker keeps track of which other routers answer pings through Tailscale.
// Heartbeats can't tell: they go through AWS.
type Tracker struct {
	ping func(ctx context.Context, addr string) error

	mu    sync.Mutex
	peers map[string]*peer // by member ID
}

type peer struct {
	addr string
	// answered is whether it ever did. If not, pings might just not be
	// possible in this tailnet, and mean nothing.
	answered bool
	misses   int
}

func (p *peer) lost() bool { return p.answered && p.misses >= pingMisses }

// New returns a Tracker without any peers. ping must fail if the node with the
// given address doesn't answer.
func New(ping func(ctx context.Context, addr string) error) *Tracker {
	return &Tracker{ping: ping, peers: map[string]*peer{}}
}

// SetPeers sets whom to ping, as addresses by member ID.
func (t *Tracker) SetPeers(addrs map[string]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	maps.DeleteFunc(t.peers, func(id string, p *peer) bool { return addrs[id] != p.addr })
	for id, addr := range addrs {
		if t.peers[id] == nil {
			t.peers[id] = &peer{addr: addr}
		}
	}
}

// Lost returns the IDs of those that no longer answer.
func (t *Tracker) Lost() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for id, p := range t.peers {
		if p.lost() {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Round pings everybody once and returns whether that changed who is lost. Run
// calls it regularly.
func (t *Tracker) Round(ctx context.Context) bool {
	t.mu.Lock()
	peers := slices.Collect(maps.Values(t.peers))
	t.mu.Unlock()

	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	errs := make([]error, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Go(func() { errs[i] = t.ping(pingCtx, p.addr) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return false // they failed because we are stopping
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	changed := false
	for i, p := range peers {
		before := p.lost()
		if errs[i] == nil {
			p.answered, p.misses = true, 0
		} else {
			p.misses++
		}
		changed = changed || p.lost() != before
	}
	return changed
}

// Run pings until ctx is done, signaling changed when who is lost changes.
func (t *Tracker) Run(ctx context.Context, changed chan<- struct{}) {
	tick := time.NewTicker(pingInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if t.Round(ctx) {
			select {
			case changed <- struct{}{}:
			default: // one is already pending
			}
		}
	}
}
