// Package cluster holds what the routers tell each other, and the rules by which
// they agree on who does what. It neither does I/O nor looks at the clock.
//
// Its subpackages store that state in particular databases.
package cluster

// Member is a router's heartbeat.
type Member struct {
	ID   string
	Zone string
	Addr string // its Tailscale address
	// Beat is different in every heartbeat. Others judge by their own clock how
	// long ago it last changed, so clocks needn't agree.
	Beat int64
	// Healthy is whether the router can go on leading.
	Healthy bool
	// Ready is whether it can also take the lead. It must be certain of its
	// state for that.
	Ready bool
	// Serving are the route tables whose subnets it advertises with approval.
	Serving []string
}

// Lease says who leads a route table.
type Lease struct {
	Table  string
	Leader string
	// Secondary is who takes over if the leader fails.
	Secondary string
	// Term increases with every change.
	Term int64
}
