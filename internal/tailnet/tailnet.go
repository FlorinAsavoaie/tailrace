// Package tailnet describes a subnet router's place in a tailnet, and the
// address ranges involved. Its subpackage tailscaled talks to the real thing.
package tailnet

import (
	"net/netip"
	"slices"

	"tailscale.com/net/tsaddr"
)

// Status is what Tailscale knows about this node.
type Status struct {
	Addr     string
	Primary  []netip.Prefix // routes this node is the primary router for
	Approved []netip.Prefix // routes this node may be the primary router for
	// Current is whether this is known not to predate the last reconnection to
	// the control plane.
	Current bool
}

// ApprovedOf returns those of the subnets that this node may be primary for.
func (s Status) ApprovedOf(subnets []netip.Prefix) []netip.Prefix {
	return slices.DeleteFunc(slices.Clone(subnets), func(p netip.Prefix) bool { return !slices.Contains(s.Approved, p) })
}

// PrimaryFor reports whether traffic for all of the subnets that this node may
// be primary for comes to it.
func (s Status) PrimaryFor(subnets []netip.Prefix) bool {
	approved := s.ApprovedOf(subnets)
	return len(approved) > 0 && ContainsAll(s.Primary, approved)
}

// IPv4Range is the range Tailscale assigns node IPv4 addresses from.
func IPv4Range() netip.Prefix { return tsaddr.CGNATRange() }

// Routable reports whether a subnet can be reached through a tailnet. Those in
// Tailscale's own ranges can't.
func Routable(subnet netip.Prefix) bool {
	return !tsaddr.CGNATRange().Overlaps(subnet) && !tsaddr.TailscaleULARange().Overlaps(subnet)
}

// ContainsAll reports whether set contains every element of subset.
func ContainsAll(set, subset []netip.Prefix) bool {
	return !slices.ContainsFunc(subset, func(p netip.Prefix) bool { return !slices.Contains(set, p) })
}
