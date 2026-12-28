// Package cloud describes a cloud provider's network in terms that don't depend
// on the provider. Its subpackages implement it for particular ones.
package cloud

import (
	"net/netip"
	"slices"
)

// Node is the machine this router runs on.
type Node struct {
	// ID is unique among the routers.
	ID string
	// Zone is the failure domain the machine is in.
	Zone string
	// NextHop is what a route needs as its target to lead to this machine. Only
	// the provider knows what it means: on AWS it is a network interface ID.
	NextHop string
	// Network is the ID of the network the machine is in, on AWS a VPC.
	Network string
	// Subnet is the ID of the subnet the machine is in, or empty if unknown.
	Subnet string
}

// RouteTable is a set of routes and the subnets that use it.
type RouteTable struct {
	ID      string
	Subnets []netip.Prefix // IPv4 and IPv6
	// Zone is the zone of all the subnets, or empty if they are in different
	// ones or the provider's subnets don't belong to zones.
	Zone   string
	Routes []Route
}

// Remote is what this router reaches through gateways to other networks that
// send answers back through route tables of this one, on AWS transit gateways.
type Remote struct {
	Ranges []netip.Prefix
	// Tables are the IDs of the route tables that answers go through.
	Tables []string
	// Err is why Tables isn't known, if that is no reason to stop serving the
	// network's own subnets.
	Err error
}

// Route is a static route in a route table.
type Route struct {
	Dest    netip.Prefix
	NextHop string // empty if the target can't be a Node
	Local   bool   // the network's built-in route to itself
	Dead    bool   // whether the target doesn't exist any more
}

// Route returns the table's route to exactly dest, if there is one.
func (t RouteTable) Route(dest netip.Prefix) (Route, bool) {
	i := slices.IndexFunc(t.Routes, func(r Route) bool { return r.Dest == dest })
	if i < 0 {
		return Route{}, false
	}
	return t.Routes[i], true
}
