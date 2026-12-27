package tailnet

import (
	"net/netip"
	"slices"
	"testing"
)

func TestHalves(t *testing.T) {
	var in, want []netip.Prefix
	for _, p := range []string{"10.231.22.0/24", "10.0.0.0/8", "2001:db8:1:2::/64", "10.0.0.1/32"} {
		in = append(in, netip.MustParsePrefix(p))
	}
	for _, p := range []string{"10.231.22.0/25", "10.231.22.128/25", "10.0.0.0/9", "10.128.0.0/9", "2001:db8:1:2::/65", "2001:db8:1:2:8000::/65"} {
		want = append(want, netip.MustParsePrefix(p))
	}
	if got := Halves(in); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
