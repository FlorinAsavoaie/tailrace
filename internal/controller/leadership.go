package controller

import (
	"context"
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

// liveMembers returns the routers that can lead.
func (c *Controller) liveMembers(ctx context.Context, members []cluster.Member, me cluster.Member, now time.Time) []cluster.Member {
	ctx, cancel := context.WithTimeout(ctx, c.pace.callTimeout())
	defer cancel()
	others := c.heartbeats.alive(members, me.ID, c.pace.interval, now)
	c.departing = map[string]bool{}
	for _, m := range others {
		c.departing[m.ID] = m.Leaving
	}

	var live []cluster.Member
	for _, m := range others {
		if !m.Healthy {
			continue
		}
		// Tailscale may lose a router whose daemon is fine and hasn't noticed.
		if me.Healthy && m.Addr != "" && c.tailnet.PeerOffline(ctx, m.Addr) {
			continue
		}
		live = append(live, m)
	}
	if me.Healthy {
		live = append(live, me)
	}
	return live
}

// lead takes and gives up leadership of tables, updating leases, and returns
// what to do about each of them.
func (c *Controller) lead(ctx context.Context, s snapshot, leases map[string]cluster.Lease) map[string]service {
	services := map[string]service{}
	for i, id := range c.tableIDs() {
		t := c.tables[id]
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
	return services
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

	if lease.Leader == me.ID && (me.Healthy || !c.leaving) {
		return true, false
	}
	ready := slices.DeleteFunc(slices.Clone(s.live), func(m cluster.Member) bool { return !m.Ready })
	_, meLive := find(me.ID)
	candidate := meLive && me.Ready &&
		cluster.BestLeader(ready, t.Zone, *lease, n) == me.ID
	if leaderLive {
		// Only the table's own zone is reason enough to replace a live leader.
		candidate = candidate && me.Zone == t.Zone && leader.Zone != t.Zone && c.readiness.settled(s.now)
	}
	// One that is handing over withdraws its routes itself.
	gone := lease.Leader != "" && !leaderLive && !c.departing[lease.Leader]
	if candidate {
		// Become able to serve first. Leading without that helps nobody.
		if slices.Contains(me.Serving, t.ID) {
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
	if !s.me.Healthy {
		return
	}
	n := 0
	renewed := false
	for _, id := range c.tableIDs() {
		lease := leases[id]
		if lease.Leader != s.me.ID {
			continue
		}
		secondary := cluster.PickSecondary(s.live, s.me, c.tables[id].Zone, n)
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
