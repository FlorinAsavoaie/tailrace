package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

const (
	syncInterval    = 2 * time.Minute
	syncVerifyAfter = 5 * time.Second
	syncTimeout     = 15 * time.Second
	maxRetryDelay   = 30 * time.Second
)

// routeSyncer reads the route tables, and corrects the routes of those that
// this router owns. Cloud APIs can be slow, so it does that in the background,
// one run at a time. Only a run's result touches the controller's state.
type routeSyncer struct {
	cfg     Config
	network Network
	store   Store
	log     *slog.Logger
	// background runs a function without waiting for it.
	background func(func())

	done     chan syncResult // to be passed to finish
	busy     bool
	next     time.Time
	failures int
}

type syncResult struct {
	read bool // whether the tables could be read
	// tables are those to serve, with what to advertise as their subnets. That
	// includes remote ranges.
	tables    []cloud.RouteTable
	conflicts []error // about tables that can't be served
	remoteErr error   // why remote ranges can't be served
	changed   bool
	err       error
}

func newRouteSyncer(cfg Config, network Network, store Store, log *slog.Logger) *routeSyncer {
	return &routeSyncer{
		cfg:        cfg,
		network:    network,
		store:      store,
		log:        log,
		background: func(f func()) { go f() },
		done:       make(chan syncResult, 1),
	}
}

// soon makes the next start not wait for the interval to pass.
func (r *routeSyncer) soon() { r.next = time.Time{} }

// start begins a run if it is time for that.
func (r *routeSyncer) start(ctx context.Context, now time.Time, owned map[string]bool) {
	if r.busy || now.Before(r.next) || ctx.Err() != nil {
		return
	}
	r.busy = true
	var ids []string
	for id, o := range owned {
		if o {
			ids = append(ids, id)
		}
	}
	r.background(func() {
		ctx, cancel := context.WithTimeout(ctx, syncTimeout)
		defer cancel()
		r.done <- r.sync(ctx, ids)
	})
}

// finish schedules the next run after one that ended with res.
func (r *routeSyncer) finish(res syncResult, now time.Time) {
	r.busy = false
	if res.err != nil {
		delay := retryDelay(r.failures)
		r.failures++
		r.next = now.Add(delay)
		r.log.Error("syncing route tables failed", "retry_in", delay, "err", res.err)
		return
	}
	r.failures = 0
	r.next = now.Add(syncInterval)
	if res.changed {
		// Another router that was just replaced might have written last.
		r.next = now.Add(syncVerifyAfter)
	}
}

// retryDelay is how long to wait after a failure that followed so many others.
func retryDelay(failures int) time.Duration {
	return min(time.Second<<min(failures, 10), maxRetryDelay)
}

// sync runs in the background, so it must not touch what start and finish do.
func (r *routeSyncer) sync(ctx context.Context, owned []string) (res syncResult) {
	tables, remote, err := r.network.RouteTables(ctx)
	if err == nil && len(tables) == 0 {
		err = errors.New("found no route tables") // rather than withdraw everything
	}
	if err != nil {
		return syncResult{err: err}
	}
	ranges, err := r.selectRemote(remote.Ranges)
	if err != nil {
		return syncResult{err: err}
	}
	if len(ranges) > 0 {
		res.remoteErr = checkRemote(remote)
	}
	res.read = true
	slices.SortFunc(tables, func(a, b cloud.RouteTable) int { return strings.Compare(a.ID, b.ID) })
	var errs []error
	for _, t := range tables {
		subnets := slices.DeleteFunc(slices.Clone(t.Subnets), func(p netip.Prefix) bool { return !tailnet.Routable(p) })
		if t.Subnets, err = r.cfg.Filter.Apply(subnets); err != nil {
			return syncResult{err: err}
		}
		if res.remoteErr == nil && slices.Contains(remote.Tables, t.ID) {
			// Whoever gets the answers has to be the one who advertises them.
			t.Subnets = append(t.Subnets, ranges...)
			slices.SortFunc(t.Subnets, netip.Prefix.Compare)
			t.Subnets = slices.Compact(t.Subnets)
		}
		if len(t.Subnets) == 0 {
			continue
		}
		if err := r.conflict(t); err != nil {
			res.conflicts = append(res.conflicts, err)
			continue
		}
		res.tables = append(res.tables, t)
		if !slices.Contains(owned, t.ID) {
			continue
		}
		for _, dest := range r.cfg.Destinations {
			changed, err := r.syncRoute(ctx, t, dest)
			res.changed = res.changed || changed
			if err != nil {
				errs = append(errs, fmt.Errorf("%s %s: %w", t.ID, dest, err))
			}
		}
	}
	res.err = errors.Join(errs...)
	return res
}

// selectRemote returns what to advertise of the ranges beyond the network.
func (r *routeSyncer) selectRemote(ranges []netip.Prefix) ([]netip.Prefix, error) {
	return r.cfg.Filter.Apply(slices.DeleteFunc(slices.Clone(ranges), func(p netip.Prefix) bool {
		// A default route would make this router an exit node.
		return p.Bits() == 0 || !tailnet.Routable(p)
	}))
}

// checkRemote returns an error if there isn't a single route table that all
// answers go through. Several may have different leaders, but only one router
// can advertise the ranges.
func checkRemote(remote cloud.Remote) error {
	switch {
	case remote.Err != nil:
		return remote.Err
	case len(remote.Tables) == 0:
		return errors.New("found no attachment to this network")
	case len(remote.Tables) > 1:
		return fmt.Errorf("the attachment's subnets use several route tables %v instead of a common one", remote.Tables)
	}
	return nil
}

// conflict returns an error if a table already routes the tailnet to something
// that can't be a router. That is somebody else's, and to advertise the subnets
// without getting their answers would only break what works.
func (r *routeSyncer) conflict(t cloud.RouteTable) error {
	for _, dest := range r.cfg.Destinations {
		if old, exists := t.Route(dest); exists && old.NextHop == "" && !old.Dead {
			return fmt.Errorf("%s already has another kind of route to %s", t.ID, dest)
		}
	}
	return nil
}

func (r *routeSyncer) syncRoute(ctx context.Context, t cloud.RouteTable, dest netip.Prefix) (changed bool, err error) {
	node := r.cfg.Node
	old, exists := t.Route(dest)
	if exists && old.NextHop == node.NextHop {
		return false, nil
	}
	log := r.log.With("table", t.ID, "destination", dest, "next_hop", node.NextHop, "previous", old.NextHop)
	if r.cfg.DryRun {
		log.Info("dry run: would point route at us")
		return false, nil
	}
	// Reading the tables took a while. Make sure we still lead.
	_, leases, err := r.store.Load(ctx)
	if err != nil {
		return false, err
	}
	if leases[t.ID].Leader != node.ID {
		return false, nil
	}
	if err := r.network.SetRoute(ctx, t, dest, node.NextHop); err != nil {
		return false, err
	}
	log.Info("route points at us")
	return true, nil
}
