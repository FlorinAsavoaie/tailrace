package cluster

import (
	"maps"
	"slices"
	"testing"
)

func TestLostByMajority(t *testing.T) {
	for _, tt := range []struct {
		name  string
		votes map[string]string // whom each can't reach
		want  string
	}{
		{"one of two", map[string]string{"a": "b", "b": "a"}, ""},
		{"one of two, one-sided", map[string]string{"a": "b", "b": ""}, ""},
		{"one of three", map[string]string{"a": "c", "b": "", "c": ""}, ""},
		{"two of three", map[string]string{"a": "c", "b": "c", "c": "ab"}, "c"},
		{"all of three", map[string]string{"a": "bc", "b": "ac", "c": "ab"}, ""},
		{"two of four", map[string]string{"a": "cd", "b": "cd", "c": "abd", "d": "abc"}, ""},
		{"three of four", map[string]string{"a": "d", "b": "d", "c": "d", "d": "abc"}, "d"},
		{"three of five, twice", map[string]string{"a": "de", "b": "de", "c": "de", "d": "abce", "e": "abcd"}, "de"},
		{"gone already", map[string]string{"a": "x", "b": "x", "c": "x"}, ""},
	} {
		var members []Member
		for _, id := range slices.Sorted(maps.Keys(tt.votes)) {
			m := Member{ID: id}
			for _, r := range tt.votes[id] {
				m.Unreachable = append(m.Unreachable, string(r))
			}
			members = append(members, m)
		}
		got := ""
		for _, id := range slices.Sorted(maps.Keys(LostByMajority(members))) {
			got += id
		}
		if got != tt.want {
			t.Errorf("%s: lost %q, want %q", tt.name, got, tt.want)
		}
	}
}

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
