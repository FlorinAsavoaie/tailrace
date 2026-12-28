// Package controller makes a group of subnet routers share the work of
// connecting a cloud network's route tables to a tailnet.
package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cidr"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
	"github.com/FlorinAsavoaie/tailrace/internal/reach"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

const (
	// approvalTimeout is how long to wait for advertised subnets to be approved
	// before letting another router try.
	approvalTimeout = 10 * time.Second

	handoverTimeout = 20 * time.Second

	// capacityInterval is how often to look whether the store's capacity has
	// been changed.
	capacityInterval = time.Minute
	capacityTimeout  = 10 * time.Second
)

// Network is the part of a cloud provider's network the controller needs.
type Network interface {
	// RouteTables returns the route tables of this router's network that are
	// used by subnets, and what this router reaches beyond that network.
	RouteTables(context.Context) ([]cloud.RouteTable, cloud.Remote, error)
	// SetRoute makes the route to dest in a table lead to nextHop, creating it
	// if the table, as returned by RouteTables, has none.
	SetRoute(ctx context.Context, table cloud.RouteTable, dest netip.Prefix, nextHop string) error
}

// Tailnet is the part of tailscaled the controller needs.
type Tailnet interface {
	// Status fails if this node isn't connected to the control plane.
	Status(context.Context) (tailnet.Status, error)
	// Doubt makes Status report Current only after hearing from the control
	// plane again.
	Doubt()
	// PeerOffline reports whether the control plane considers the node with
	// the given address offline.
	PeerOffline(ctx context.Context, addr string) bool
	// Ping fails if the node with the given address doesn't answer.
	Ping(ctx context.Context, addr string) error
	AdvertisedRoutes(context.Context) ([]netip.Prefix, error)
	Advertise(context.Context, []netip.Prefix) error
}

// Store is what the routers coordinate through. It must be strongly consistent.
type Store interface {
	Heartbeat(context.Context, cluster.Member) error
	Leave(ctx context.Context, id string) error
	// Load returns all heartbeats, and the leases by route table.
	Load(context.Context) ([]cluster.Member, map[string]cluster.Lease, error)
	// SetLease stores l if the current lease's term is l.Term-1, and reports
	// whether it was. A route table without a lease has term 0.
	SetLease(ctx context.Context, l cluster.Lease) (bool, error)
	// Capacity returns how many Heartbeats and Loads per second the store can
	// take from all routers together, or 0 if there is no limit.
	Capacity(context.Context) (float64, error)
}

// Config is what a Controller works on. All but Node must be the same on all
// routers.
type Config struct {
	Node         cloud.Node
	Filter       cidr.Filter    // which addresses to advertise
	Destinations []netip.Prefix // the routes that lead to the tailnet
	// SameZoneOnly keeps routers from serving route tables of other zones than
	// their own, even if nobody else can. Nobody serves tables without a single
	// zone then.
	SameZoneOnly bool
	// DryRun logs changes instead of making them.
	DryRun bool
}

// Controller makes one router serve each route table: it advertises the table's
// subnets to the tailnet and is the target of the table's routes to the tailnet,
// so that traffic takes the same router both ways.
//
// The routers elect that router, the leader, through the Store. Only a table's
// leader advertises its subnets, because Tailscale offers no say in which of
// several advertising routers it uses. When leadership moves, the old leader
// keeps advertising until the new one is ready. The table's routes follow once
// Tailscale has actually switched to the leader.
//
// If the old leader is gone, Tailscale may take a minute to notice and to switch.
// The new one then also advertises each subnet as two halves. Being more
// specific, they take effect at once.
type Controller struct {
	cfg     Config
	tailnet Tailnet
	store   Store
	log     *slog.Logger
	changes *changeLog

	tables     map[string]cloud.RouteTable // as last read
	tablesRead bool
	routes     *routeSyncer
	hooks      *hookRunner
	owned      map[string]bool // whose routes should point at us

	pace       pacer
	heartbeats *heartbeats
	reach      *reach.Tracker
	// departing are the routers that are handing over.
	departing map[string]bool

	readiness  readiness
	unapproved map[string]time.Time // since when advertised without approval
	leading    map[string]bool
	leaving    bool
	left       bool
}

// New returns a Controller that does nothing until Run is called.
func New(cfg Config, network Network, tn Tailnet, store Store, hooks Hooks, log *slog.Logger) *Controller {
	changes := newChangeLog(log)
	return &Controller{
		cfg:        cfg,
		tailnet:    tn,
		store:      store,
		log:        log,
		changes:    changes,
		tables:     map[string]cloud.RouteTable{},
		routes:     newRouteSyncer(cfg, network, store, log),
		hooks:      newHookRunner(cfg, hooks, log, changes),
		owned:      map[string]bool{},
		pace:       newPacer(),
		heartbeats: newHeartbeats(),
		reach:      reach.New(tn.Ping),
		unapproved: map[string]time.Time{},
		leading:    map[string]bool{},
	}
}

// Run works until ctx is done. A value on changed means that tailscaled
// announced a change that may affect us.
//
// If handover then returns true, Run hands everything to other routers before
// it returns. Otherwise everything stays as it is, for the next start.
func (c *Controller) Run(ctx context.Context, changed chan struct{}, handover func() bool) {
	go c.reach.Run(ctx, changed)
	capacity := make(chan capacityResult)
	go c.watchCapacity(ctx, capacity)
	for ctx.Err() == nil {
		c.tick(ctx, time.Now())
		select {
		case <-ctx.Done():
		case <-changed:
		case r := <-c.routes.done:
			c.finishSync(r, time.Now())
		case r := <-c.hooks.done:
			c.hooks.finish(r, time.Now())
		case r := <-capacity:
			c.updateCapacity(r)
		case <-time.After(c.pace.wait(c.reach.Lost(), time.Now())):
		}
	}
	if handover() {
		c.handOver(context.WithoutCancel(ctx), changed)
	}
}

type capacityResult struct {
	capacity float64
	err      error
}

// watchCapacity reads the store's capacity regularly until ctx is done.
func (c *Controller) watchCapacity(ctx context.Context, results chan<- capacityResult) {
	tick := time.NewTicker(capacityInterval)
	defer tick.Stop()
	for {
		callCtx, cancel := context.WithTimeout(ctx, capacityTimeout)
		capacity, err := c.store.Capacity(callCtx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case results <- capacityResult{capacity, err}:
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Controller) updateCapacity(r capacityResult) {
	c.changes.log("capacity", r.err, "reading the store's capacity failed, keeping the pace as it is", "reading the store's capacity works")
	if r.err == nil {
		c.pace.capacity = r.capacity
	}
}

// adaptPace chooses how often to check in from now on.
func (c *Controller) adaptPace(routers int) {
	before := c.pace.interval
	err := c.pace.adapt(routers)
	c.changes.log("pace", err, "the store's capacity is too small, which may delay taking over", "the store's capacity is sufficient")
	if c.pace.interval != before {
		c.log.Info("heartbeat interval changed", "interval", c.pace.interval, "previous", before, "routers", routers)
	}
}

// handOver works until other routers have taken over, or it takes too long.
func (c *Controller) handOver(ctx context.Context, changed <-chan struct{}) {
	c.log.Info("handing over to other routers")
	c.leaving = true
	tickCtx, cancel := context.WithTimeout(ctx, handoverTimeout)
	defer cancel()
	for tickCtx.Err() == nil {
		c.tick(tickCtx, time.Now())
		if c.left {
			c.log.Info("handed over")
			break
		}
		select {
		case <-tickCtx.Done():
			c.log.Warn("handing over took too long")
		case <-changed:
		case r := <-c.routes.done:
			c.finishSync(r, time.Now())
		case <-time.After(c.pace.hurried()):
		}
	}

	ctx, cancel = context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	if err := c.store.Leave(ctx, c.cfg.Node.ID); err != nil {
		c.log.Warn("removing heartbeat failed", "err", err)
	}
}

// snapshot is what a tick bases its decisions on.
type snapshot struct {
	now        time.Time
	status     tailnet.Status
	advertised []netip.Prefix // by tailscaled, at the start of the tick
	me         cluster.Member
	live       []cluster.Member // that can lead, which may include me
}

func (s snapshot) advertises(t cloud.RouteTable) bool {
	return len(t.Subnets) > 0 && tailnet.ContainsAll(s.advertised, t.Subnets)
}

// service is what to do about a route table.
type service struct {
	advertise bool // its subnets
	split     bool // and their halves
}

func (c *Controller) tick(ctx context.Context, now time.Time) {
	announced := false // whether the others know that we are ready
	defer func() {
		c.routes.start(ctx, now, c.owned)
		if !c.leaving {
			c.hooks.start(ctx, now, announced)
		}
	}()

	st, advertised, err := c.tailnetState(ctx)
	online := err == nil
	c.changes.log("tailscale", err, "tailscale is not usable", "tailscale is connected")
	s := snapshot{now: now, status: st, advertised: advertised}
	s.me = c.heartbeat(s, online)

	members, leases, err := c.exchange(ctx, s.me)
	c.changes.log("store", err, "coordination failed, keeping everything as it is", "coordination works")
	if err != nil {
		return
	}
	announced = s.me.Ready && c.tablesRead
	s.live = c.liveMembers(ctx, members, s.me, now)
	services := c.lead(ctx, s, leases)
	c.appointSecondaries(ctx, leases, s)

	if !online {
		clear(c.owned)
		return
	}
	c.advertise(ctx, services, advertised)
	c.updateOwned(st)
	if c.leaving {
		c.left = c.handedOver(s, services)
	}
}

func (c *Controller) tailnetState(ctx context.Context) (st tailnet.Status, advertised []netip.Prefix, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	if st, err = c.tailnet.Status(ctx); err != nil {
		return tailnet.Status{}, nil, err
	}
	if advertised, err = c.tailnet.AdvertisedRoutes(ctx); err != nil {
		return st, nil, err
	}
	return st, advertised, nil
}

// heartbeat returns what to tell the others about this router.
func (c *Controller) heartbeat(s snapshot, online bool) cluster.Member {
	ready := c.readiness.update(online, s.status.Current, s.now)
	me := cluster.Member{
		ID:       c.cfg.Node.ID,
		Zone:     c.cfg.Node.Zone,
		Addr:     s.status.Addr,
		Beat:     s.now.UnixNano(),
		Interval: c.pace.interval,
		Healthy:  online && !c.readiness.fenced && !c.leaving,
		Ready:    ready && c.hooks.prepared && !c.leaving,
		Leaving:  c.leaving,
	}
	if online {
		me.Unreachable = c.reach.Lost()
	}
	var unapproved []netip.Prefix
	for _, id := range c.tableIDs() {
		t := c.tables[id]
		advertising, approved := s.advertises(t), s.status.ApprovedOf(t.Subnets)
		if !advertising || len(approved) == len(t.Subnets) {
			delete(c.unapproved, id)
		} else if c.unapproved[id].IsZero() {
			c.unapproved[id] = s.now
		}
		since := c.unapproved[id]
		waited := !since.IsZero() && s.now.Sub(since) >= approvalTimeout
		// Tailscale decides about all of them at once, so if some are approved,
		// there is no point in waiting for the others.
		if advertising && len(approved) > 0 {
			me.Serving = append(me.Serving, id)
			if waited {
				unapproved = append(unapproved, slices.DeleteFunc(slices.Clone(t.Subnets), func(p netip.Prefix) bool { return slices.Contains(approved, p) })...)
			}
		} else if waited {
			me.Unfit = append(me.Unfit, id)
		}
	}
	var partly error
	if len(unapproved) > 0 {
		partly = fmt.Errorf("subnets %v", unapproved)
	}
	c.changes.log("unapproved", partly, "some advertised subnets are not approved in Tailscale, so only the others are served", "all advertised subnets of the tables served are approved")
	var unfit error
	if len(me.Unfit) > 0 {
		unfit = fmt.Errorf("route tables %v", me.Unfit)
	}
	c.changes.log("unfit", unfit, "advertised subnets are not approved in Tailscale, so this router can't serve them", "advertised subnets are approved")
	return me
}

// exchange publishes our heartbeat and returns everybody's state.
func (c *Controller) exchange(ctx context.Context, me cluster.Member) ([]cluster.Member, map[string]cluster.Lease, error) {
	if !c.cfg.DryRun {
		hbCtx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
		defer cancel()
		if err := c.store.Heartbeat(hbCtx, me); err != nil {
			return nil, nil, err
		}
	}
	loadCtx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	return c.store.Load(loadCtx)
}

// advertise makes tailscaled advertise what the services need.
func (c *Controller) advertise(ctx context.Context, services map[string]service, have []netip.Prefix) {
	if !c.tablesRead {
		return // don't withdraw what we just haven't read yet
	}
	var want []netip.Prefix
	for id, s := range services {
		if s.advertise {
			want = append(want, c.tables[id].Subnets...)
			if s.split {
				want = append(want, tailnet.Halves(c.tables[id].Subnets)...)
			}
		}
	}
	for _, p := range have {
		if p.Bits() == 0 {
			want = append(want, p) // being an exit node is not ours to change
		}
	}
	slices.SortFunc(want, netip.Prefix.Compare)
	want = slices.Compact(want)
	have = slices.SortedFunc(slices.Values(have), netip.Prefix.Compare)
	if slices.Equal(want, have) {
		c.changes.log("advertise", nil, "", "")
		return
	}
	if c.cfg.DryRun {
		c.changes.log("advertise", fmt.Errorf("%v instead of %v", want, have), "dry run: would advertise other routes", "")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	err := c.tailnet.Advertise(ctx, want)
	c.changes.log("advertise", err, "advertising routes failed", "advertising routes works again")
	if err == nil {
		c.log.Info("advertised routes changed", "routes", want, "previous", have)
	}
}

// updateOwned decides which tables' routes should point at us: those we lead,
// once Tailscale sends us the traffic for their subnets.
func (c *Controller) updateOwned(st tailnet.Status) {
	for id, t := range c.tables {
		owned := c.leading[id] && st.PrimaryFor(t.Subnets)
		if owned && !c.owned[id] {
			c.log.Info("became the primary router", "table", id, "subnets", t.Subnets)
			c.routes.soon()
		}
		c.owned[id] = owned
	}
}

// handedOver reports whether nobody needs us any more.
func (c *Controller) handedOver(s snapshot, services map[string]service) bool {
	for id, t := range c.tables {
		successors := c.eligible(s.live, t)
		if !slices.ContainsFunc(successors, func(m cluster.Member) bool { return m.ID != s.me.ID }) {
			continue // there is nobody to hand it over to
		}
		// Stay until the control plane has confirmed that our routes are gone.
		// Otherwise it may not have heard of it, and keep sending traffic here.
		if services[id].advertise || slices.ContainsFunc(t.Subnets, func(p netip.Prefix) bool { return slices.Contains(s.status.Approved, p) }) {
			return false
		}
	}
	return true
}

// tableIDs returns the IDs of the tables to serve in an order that is the same on
// all routers.
func (c *Controller) tableIDs() []string { return slices.Sorted(maps.Keys(c.tables)) }

func (c *Controller) finishSync(r syncResult, now time.Time) {
	if r.read {
		c.changes.log("conflicts", errors.Join(r.conflicts...), "leaving these route tables alone", "no route tables with conflicts any more")
		c.changes.log("remote", r.remoteErr, "not advertising what is behind transit gateways", "nothing keeps from advertising what is behind transit gateways any more")
		var nothing error
		if len(r.tables) == 0 {
			nothing = errors.New("no route table has subnets that may be advertised")
		}
		c.changes.log("nothing", nothing, "there is nothing to serve", "there are route tables to serve")
		tables := map[string]cloud.RouteTable{}
		for _, t := range r.tables {
			if old, ok := c.tables[t.ID]; !ok || !slices.Equal(old.Subnets, t.Subnets) || old.Zone != t.Zone {
				c.log.Info("read route table", "table", t.ID, "subnets", t.Subnets, "zone", t.Zone)
			}
			tables[t.ID] = t
		}
		for id := range c.tables {
			if _, ok := tables[id]; !ok {
				c.log.Info("not serving route table any more", "table", id)
				delete(c.owned, id)
				delete(c.leading, id)
				delete(c.unapproved, id)
			}
		}
		c.tables = tables
		c.tablesRead = true
	}
	c.routes.finish(r, now)
}
