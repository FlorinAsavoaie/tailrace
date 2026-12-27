// Package cidr selects parts of address ranges.
package cidr

import (
	"net/netip"

	"go4.org/netipx"
)

// Filter selects addresses. Its zero value selects all.
type Filter struct {
	Include []netip.Prefix // if empty, everything
	Exclude []netip.Prefix // takes precedence over Include
}

// Apply returns what the filter selects of each prefix. It splits those that it
// selects only partly.
func (f Filter) Apply(prefixes []netip.Prefix) ([]netip.Prefix, error) {
	var include netipx.IPSetBuilder
	for _, p := range f.Include {
		include.AddPrefix(p)
	}
	included, err := include.IPSet()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	// One at a time, because a set would merge neighbors.
	for _, p := range prefixes {
		var b netipx.IPSetBuilder
		b.AddPrefix(p)
		if len(f.Include) > 0 {
			b.Intersect(included)
		}
		for _, e := range f.Exclude {
			b.RemovePrefix(e)
		}
		selected, err := b.IPSet()
		if err != nil {
			return nil, err
		}
		out = append(out, selected.Prefixes()...)
	}
	return out, nil
}
