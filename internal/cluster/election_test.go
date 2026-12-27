package cluster

import (
	"testing"
)

func TestSecondariesAreSpread(t *testing.T) {
	live := []Member{{ID: "a", Zone: "a"}, {ID: "b", Zone: "b"}, {ID: "c", Zone: "c"}}
	count := map[string]int{}
	for _, leader := range live {
		for n := range 4 {
			count[PickSecondary(live, leader, leader.Zone, n)]++
		}
	}
	for id, n := range count {
		if n != 4 {
			t.Errorf("%s is secondary for %d of 12 tables, want 4", id, n)
		}
	}
	// A second router in the zone is the better choice.
	live = append(live, Member{ID: "a2", Zone: "a"})
	if got := PickSecondary(live, live[0], "a", 1); got != "a2" {
		t.Errorf("secondary = %s, want a2", got)
	}
}
