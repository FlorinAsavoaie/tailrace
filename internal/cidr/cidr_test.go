package cidr

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func parse(s string) []netip.Prefix {
	var out []netip.Prefix
	for f := range strings.FieldsSeq(s) {
		out = append(out, netip.MustParsePrefix(f))
	}
	return out
}

func TestApply(t *testing.T) {
	for _, tt := range []struct{ name, in, include, exclude, want string }{
		{"no lists", "10.0.0.0/24 10.0.1.0/24 fd00::/64", "", "", "10.0.0.0/24 10.0.1.0/24 fd00::/64"},
		{"include", "10.0.0.0/24 10.1.0.0/24", "10.1.0.0/16", "", "10.1.0.0/24"},
		{"include a part", "10.0.0.0/8", "10.1.0.0/16 192.168.0.0/16", "", "10.1.0.0/16"},
		{"include drops the other family", "10.0.0.0/24 fd00::/64", "10.0.0.0/8", "", "10.0.0.0/24"},
		{"exclude", "10.0.0.0/24 10.1.0.0/24", "", "10.1.0.0/16", "10.0.0.0/24"},
		{"exclude a part", "10.0.0.0/24", "", "10.0.0.0/26", "10.0.0.64/26 10.0.0.128/25"},
		{"exclude wins", "10.0.0.0/23", "10.0.0.0/23", "10.0.1.0/24", "10.0.0.0/24"},
		{"nothing left", "10.0.0.0/24", "", "10.0.0.0/8", ""},
	} {
		got, err := Filter{Include: parse(tt.include), Exclude: parse(tt.exclude)}.Apply(parse(tt.in))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, parse(tt.want)) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}
