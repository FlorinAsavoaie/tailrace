package cluster

import (
	"cmp"
	"slices"
)

// ring returns the members in a fixed order, starting after the given one.
func ring(members []Member, after Member) []Member {
	order := func(a, b Member) int { return cmp.Or(cmp.Compare(a.Zone, b.Zone), cmp.Compare(a.ID, b.ID)) }
	sorted := slices.SortedFunc(slices.Values(members), order)
	i, found := slices.BinarySearchFunc(sorted, after, order)
	if found {
		i++
	}
	return slices.Concat(sorted[i:], sorted[:i])
}

// InZone returns the members in the given zone. Nobody is in the zone "", which
// is that of route tables without a single one.
func InZone(members []Member, zone string) []Member {
	return slices.DeleteFunc(slices.Clone(members), func(m Member) bool { return zone == "" || m.Zone != zone })
}

// BestLeader returns who should lead a route table that has lost its leader:
// a router in the table's own zone, else the secondary, else
// anyone. Tables without any preference are spread by their index n.
func BestLeader(live []Member, zone string, lease Lease, n int) string {
	if len(live) == 0 {
		return ""
	}
	order := ring(live, Member{})
	n %= len(order)
	order = slices.Concat(order[n:], order[:n])
	for _, m := range order {
		if zone != "" && m.Zone == zone {
			return m.ID
		}
	}
	for _, m := range order {
		if m.ID == lease.Secondary {
			return m.ID
		}
	}
	return order[0].ID
}

// PickSecondary returns who should take over from leader for the n-th of the
// tables it leads, or "" if there is nobody.
//
// It prefers another router in the table's zone. Otherwise it goes
// around the ring of routers, so that with one router and table per zone each
// router is secondary for one other, and the tables of a router that leads
// several are spread over the rest.
func PickSecondary(live []Member, leader Member, zone string, n int) string {
	others := slices.DeleteFunc(ring(live, leader), func(m Member) bool { return m.ID == leader.ID })
	if len(others) == 0 {
		return ""
	}
	for _, m := range others {
		if zone != "" && m.Zone == zone {
			return m.ID
		}
	}
	return others[n%len(others)].ID
}

// LostByMajority returns the IDs of the members that more than half of all
// members can't reach. Without such a majority, as with one of two, nobody can
// say which side of a broken connection is at fault.
func LostByMajority(members []Member) map[string]bool {
	votes := map[string]int{}
	for _, voter := range members {
		var against []string
		for _, m := range members {
			if m.ID != voter.ID && slices.Contains(voter.Unreachable, m.ID) {
				against = append(against, m.ID)
			}
		}
		if len(against) == len(members)-1 {
			continue // it reaches nobody, so it is probably cut off itself
		}
		for _, id := range against {
			votes[id]++
		}
	}
	lost := map[string]bool{}
	for id, n := range votes {
		if 2*n > len(members) {
			lost[id] = true
		}
	}
	return lost
}
