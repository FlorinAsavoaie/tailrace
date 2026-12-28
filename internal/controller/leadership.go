package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

const (
	// leaseExpiry is when the store may delete the lease of a route table that
	// nobody leads any more, such as one that no longer exists.
	leaseExpiry = 24 * time.Hour
	// leaseRenewal is how often a leader renews its leases.
	leaseRenewal = 6 * time.Hour
)

// liveMembers returns the routers that can lead, and tracks whom to ping.
func (c *Controller) liveMembers(ctx context.Context, members []cluster.Member, me cluster.Member, now time.Time) []cluster.Member {
	ctx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	others := c.heartbeats.alive(members, me.ID, c.pace.interval, now)
	c.adaptPace(1 + len(others))
	addrs := map[string]string{}
	c.departing = map[string]bool{}
	for _, m := range others {
		c.departing[m.ID] = m.Leaving
		if m.Addr != "" {
			addrs[m.ID] = m.Addr
		}
	}
	c.reach.SetPeers(addrs)

	lost := cluster.LostByMajority(append([]cluster.Member{me}, others...))
	var err error
	if len(lost) > 0 {
		err = fmt.Errorf("%v", slices.Sorted(maps.Keys(lost)))
	}
	c.changes.log("lost", err, "most routers can't reach these through Tailscale", "most routers reach each other through Tailscale again")

	var live []cluster.Member
	for _, m := range others {
		if !m.Healthy || lost[m.ID] {
			continue
		}
		// Tailscale may lose a router whose daemon is fine and hasn't noticed.
		if me.Healthy && m.Addr != "" && c.tailnet.PeerOffline(ctx, m.Addr) {
			continue
		}
		live = append(live, m)
	}
	if lost[me.ID] {
		c.readiness.restart()
	} else if me.Healthy {
		live = append(live, me)
	}
	return live
}

// lead takes and gives up leadership of tables, updating leases, and returns
// what to do about each of them.
func (c *Controller) lead(ctx context.Context, s snapshot, leases map[string]cluster.Lease) map[string]service {
	services := map[string]service{}
	var orphans []string
	for i, id := range c.tableIDs() {
		t := c.tables[id]
		if len(c.eligible(s.live, t)) == 0 && len(s.live) > 0 {
			orphans = append(orphans, id)
		}
		lease := leases[id]
		lease.Table = id
		advertise, takeOver := c.elect(ctx, s, t, i, &lease)
		services[id] = service{
			advertise: advertise,
			// Keep the halves until Tailscale has switched the subnets themselves.
			split: (takeOver || tailnet.ContainsAll(s.advertised, tailnet.Halves(t.Subnets))) &&
				!s.status.Switched(t.Subnets),
		}
		leases[id] = lease
		if leading := lease.Leader == s.me.ID; leading != c.leading[id] {
			c.leading[id] = leading
			c.log.Info("leader changed", "table", id, "leader", lease.Leader, "leading", leading)
		}
	}
	var err error
	if len(orphans) > 0 {
		err = fmt.Errorf("route tables %v", orphans)
	}
	c.changes.log("orphans", err, "no working router is in the zone of these, so nobody may serve them", "all route tables have a router in their zone again")
	return services
}

// eligible returns the live routers that may serve a route table.
func (c *Controller) eligible(live []cluster.Member, t cloud.RouteTable) []cluster.Member {
	if !c.cfg.SameZoneOnly {
		return live
	}
	return cluster.InZone(live, t.Zone)
}

// elect decides about the leadership of the n-th table, updating lease if we
// take it. It returns whether to advertise the table's subnets, and whether that
// is to take over from a leader that is gone.
func (c *Controller) elect(ctx context.Context, s snapshot, t cloud.RouteTable, n int, lease *cluster.Lease) (advertise, takeOver bool) {
	me, advertising := s.me, s.advertises(t)
	find := func(id string) (cluster.Member, bool) {
		i := slices.IndexFunc(s.live, func(m cluster.Member) bool { return m.ID == id })
		if i < 0 {
			return cluster.Member{}, false
		}
		return s.live[i], true
	}
	leader, leaderLive := find(lease.Leader)
	unfit := func(m cluster.Member) bool { return slices.Contains(m.Unfit, t.ID) }
	eligible := c.eligible(s.live, t)

	if c.cfg.SameZoneOnly && (t.Zone == "" || me.Zone != t.Zone) {
		// We may still serve it from before that was forbidden. Go on only for as
		// long as a router that may is about to take over.
		successor := slices.ContainsFunc(eligible, func(m cluster.Member) bool { return !unfit(m) })
		taken := leaderLive && leader.ID != me.ID && slices.Contains(leader.Serving, t.ID)
		return advertising && successor && !taken, false
	}

	if lease.Leader == me.ID && (me.Healthy || !c.leaving) {
		return true, false
	}
	// Handing a table back to its own zone is the only good reason to lose it.
	handedBack := t.Zone != "" && leader.Zone == t.Zone && me.Zone != t.Zone
	// If there is no lease at all, it was deleted, and nobody has replaced us.
	replaced := c.leading[t.ID] && lease.Leader != ""
	if replaced && !handedBack && me.Healthy {
		c.log.Warn("another router took over although we seemed fine", "table", t.ID, "leader", lease.Leader)
		c.readiness.fence()
		c.tailnet.Doubt()
		return advertising, false
	}

	ready := slices.DeleteFunc(slices.Clone(eligible), func(m cluster.Member) bool { return !m.Ready })
	fit := slices.DeleteFunc(slices.Clone(ready), unfit)
	_, meLive := find(me.ID)
	candidate := meLive && me.Ready && !c.readiness.fenced &&
		(cluster.BestLeader(ready, t.Zone, *lease, n) == me.ID || cluster.BestLeader(fit, t.Zone, *lease, n) == me.ID)
	// A leader that may not serve the table any more has withdrawn, unless it is
	// waiting for us.
	withdrawn := c.cfg.SameZoneOnly && leader.Zone != t.Zone && !slices.Contains(leader.Serving, t.ID)
	if leaderLive && !unfit(leader) && !withdrawn {
		// Only the table's own zone is reason enough to replace a live leader.
		candidate = candidate && me.Zone == t.Zone && leader.Zone != t.Zone && c.readiness.settled(s.now)
	}
	// One that is handing over withdraws its routes itself.
	gone := lease.Leader != "" && !leaderLive && !c.departing[lease.Leader]
	if candidate {
		// Become able to serve first. Leading without that helps nobody.
		if slices.Contains(me.Serving, t.ID) && !c.cfg.DryRun {
			next := cluster.Lease{Table: t.ID, Leader: me.ID, Term: lease.Term + 1, Expires: s.now.Add(leaseExpiry)}
			if c.setLease(ctx, next) {
				*lease = next
			}
		}
		return true, gone
	}
	// Bridge the time until the leader is ready.
	return advertising && !(leaderLive && slices.Contains(leader.Serving, t.ID)), false
}

// appointSecondaries chooses a secondary for each table we lead, and renews the
// leases.
func (c *Controller) appointSecondaries(ctx context.Context, leases map[string]cluster.Lease, s snapshot) {
	// One that has just been replaced for some table is about to be for the others.
	// Another secondary would only get in the way of the one that is taking over.
	if !s.me.Healthy || c.readiness.fenced || c.cfg.DryRun {
		return
	}
	n := 0
	renewed := false
	for _, id := range c.tableIDs() {
		lease := leases[id]
		if lease.Leader != s.me.ID {
			continue
		}
		secondary := cluster.PickSecondary(c.eligible(s.live, c.tables[id]), s.me, c.tables[id].Zone, n)
		n++
		appoint := secondary != lease.Secondary
		if !appoint {
			// One at a time, so that a slow store doesn't delay our heartbeat.
			if renewed || lease.Expires.Sub(s.now) > leaseExpiry-leaseRenewal {
				continue
			}
			renewed = true
		}
		lease.Secondary = secondary
		lease.Term++
		lease.Expires = s.now.Add(leaseExpiry)
		if c.setLease(ctx, lease) && appoint {
			c.log.Info("secondary appointed", "table", id, "secondary", secondary)
		}
	}
}

func (c *Controller) setLease(ctx context.Context, l cluster.Lease) bool {
	ctx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	ok, err := c.store.SetLease(ctx, l)
	if err != nil {
		c.log.Error("updating lease failed", "table", l.Table, "err", err)
	}
	return ok
}
