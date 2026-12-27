// Package cluster holds what the routers tell each other, and the rules by which
// they agree on who does what. It neither does I/O nor looks at the clock.
//
// Its subpackages store that state in particular databases.
package cluster

import "time"

// Member is a router's heartbeat.
type Member struct {
	ID   string
	Zone string
	Addr string // its Tailscale address
	// Beat is different in every heartbeat. Others judge by their own clock how
	// long ago it last changed, so clocks needn't agree.
	Beat int64
	// Interval is how long to expect between heartbeats, or zero if unknown.
	Interval time.Duration
	// Healthy is whether the router can go on leading.
	Healthy bool
	// Ready is whether it can also take the lead. It must be certain of its
	// state for that.
	Ready bool
	// Leaving is whether it is handing over because its machine shuts down.
	Leaving bool
	// Serving are the route tables whose subnets it advertises with approval.
	Serving []string
	// Unfit are the route tables whose subnets it advertises without getting
	// them approved.
	Unfit []string
	// Unreachable are the routers that it can't reach through Tailscale.
	Unreachable []string
}

// Lease says who leads a route table.
type Lease struct {
	Table  string
	Leader string
	// Secondary is who takes over if the leader fails.
	Secondary string
	// Term increases with every change.
	Term int64
	// Expires is when the store may delete the lease, or zero if it was stored
	// by a version that doesn't say. The leader renews it long before. It plays
	// no role in deciding who leads.
	Expires time.Time
}
