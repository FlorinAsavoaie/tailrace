package controller

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cidr"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

func prefixes(cidrs ...string) (out []netip.Prefix) {
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// newRemoteSim adds a transit gateway, attached to a subnet in each zone.
func newRemoteSim(t *testing.T) *sim {
	s := newSim(t)
	s.tables["rtb-tgw"] = &cloud.RouteTable{
		ID: "rtb-tgw", Subnets: prefixes("10.0.9.0/28", "10.0.9.16/28", "10.0.9.32/28"),
		Routes: []cloud.Route{{Dest: netip.MustParsePrefix("10.0.0.0/16"), Local: true}},
	}
	s.remote = cloud.Remote{Ranges: prefixes("10.1.0.0/16", "10.2.0.0/16"), Tables: []string{"rtb-tgw"}}
	return s
}

func (s *sim) startAll() {
	for _, id := range []string{"a", "b", "c"} {
		s.start(id)
	}
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	clear(s.unserved)
}

// wantAdvertised checks who advertises something, and that nobody else does.
func (s *sim) wantAdvertised(p, want string) {
	s.t.Helper()
	for id, r := range s.routers {
		if got := r.running && slices.Contains(r.advertised, netip.MustParsePrefix(p)); got != (id == want) {
			s.t.Errorf("%s advertises %s: %v, want only %q to", id, p, got, want)
		}
	}
}

func TestRemoteRangesMoveWithTheirTable(t *testing.T) {
	for name, tc := range map[string]struct {
		fail    func(*router)
		allowed int
	}{
		"crash":   {(*router).crash, 8},
		"cut off": {(*router).cutOff, 8},
		"reboot":  {func(r *router) { r.leaving = true }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRemoteSim(t)
			s.startAll()
			leader := s.leases["rtb-tgw"].Leader
			s.wantAdvertised("10.1.0.0/16", leader)
			s.wantAdvertised("10.2.0.0/16", leader)
			s.run(10 * time.Minute)
			s.wantUnserved(nil)

			secondary := s.leases["rtb-tgw"].Secondary
			tc.fail(s.routers[leader])
			s.run(3 * time.Minute)
			s.wantLeaders(map[string]string{"rtb-tgw": secondary})
			s.wantUnserved(map[string]int{"rtb-tgw": tc.allowed, "remote": tc.allowed, "rtb-" + leader: tc.allowed})
			if got := s.routers[secondary].advertised; slices.Contains(got, netip.MustParsePrefix("10.1.0.0/17")) {
				t.Errorf("%s advertises %v, want no halves any more", secondary, got)
			}
		})
	}
}

func TestRemoteRangesWithoutApproval(t *testing.T) {
	s := newRemoteSim(t)
	s.refused = prefixes("10.2.0.0/16")
	s.startAll()
	s.run(time.Minute)
	s.wantUnserved(nil)
	// The table is served even if none of the ranges are approved.
	s.refused = prefixes("10.1.0.0/16", "10.2.0.0/16")
	s.run(time.Minute)
	s.wantUnserved(map[string]int{"remote": 60})
}

func TestRemoteRangesAreFiltered(t *testing.T) {
	for name, tc := range map[string]struct {
		filter cidr.Filter
		ranges []netip.Prefix
		want   []netip.Prefix // by the leader of rtb-tgw, for that table
	}{
		"attachment subnets excluded": {
			cidr.Filter{Exclude: prefixes("10.0.9.0/24")}, prefixes("10.1.0.0/16"), prefixes("10.1.0.0/16")},
		"partly excluded": {
			cidr.Filter{Exclude: prefixes("10.0.9.0/24", "10.1.0.0/17")}, prefixes("10.1.0.0/16"), prefixes("10.1.128.0/17")},
		"excluded": {
			cidr.Filter{Exclude: prefixes("10.0.9.0/24", "10.1.0.0/16")}, prefixes("10.1.0.0/16", "10.2.0.0/16"), prefixes("10.2.0.0/16")},
		"not included": {
			cidr.Filter{Include: prefixes("10.0.0.0/22")}, prefixes("10.1.0.0/16"), nil},
		"partly included": {
			cidr.Filter{Include: prefixes("10.0.0.0/22", "10.1.2.0/24")}, prefixes("10.1.0.0/16"), prefixes("10.1.2.0/24")},
		"included twice": {
			cidr.Filter{Include: prefixes("10.0.0.0/22", "10.1.2.0/24")}, prefixes("10.1.0.0/16", "10.1.0.0/20"), prefixes("10.1.2.0/24")},
		"covers an excluded subnet of the VPC": {
			cidr.Filter{Exclude: prefixes("10.0.8.0/21")}, prefixes("10.0.0.0/20"), prefixes("10.0.0.0/21")},
		"default routes": {
			cidr.Filter{Exclude: prefixes("10.0.9.0/24")}, prefixes("0.0.0.0/0", "::/0", "10.1.0.0/16"), prefixes("10.1.0.0/16")},
		"only a default route": {
			cidr.Filter{Include: prefixes("10.0.0.0/22")}, prefixes("0.0.0.0/0"), nil},
		"Tailscale's ranges": {
			cidr.Filter{Exclude: prefixes("10.0.9.0/24")}, prefixes("100.64.0.0/16", "fd7a:115c:a1e0::/48", "10.1.0.0/16"), prefixes("10.1.0.0/16")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRemoteSim(t)
			s.filter, s.remote.Ranges = tc.filter, tc.ranges
			s.startAll()
			var got []netip.Prefix
			for id, r := range s.routers {
				own := s.tables["rtb-"+id].Subnets
				got = append(got, slices.DeleteFunc(slices.Clone(r.advertised), func(p netip.Prefix) bool { return slices.Contains(own, p) })...)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("advertised %v, want %v", got, tc.want)
			}
		})
	}
}

// Without knowing which way the answers go, only the ranges must be left out.
func TestRemoteRangesWithoutSingleTable(t *testing.T) {
	for name, tc := range map[string]struct {
		tables []string
		err    error
	}{
		"no attachment":  {nil, nil},
		"several tables": {[]string{"rtb-a", "rtb-tgw"}, nil},
		"no permission":  {nil, errors.New("no permission")},
	} {
		t.Run(name, func(t *testing.T) {
			s := newRemoteSim(t)
			s.remote.Tables, s.remote.Err = tc.tables, tc.err
			s.startAll()
			s.wantAdvertised("10.1.0.0/16", "")
			s.wantAdvertised("10.0.9.0/28", s.leases["rtb-tgw"].Leader)
			s.run(time.Minute)
			s.wantUnserved(nil)
		})
	}
}

func TestRemoteRangesOfForeignTableAreNotServed(t *testing.T) {
	s := newRemoteSim(t)
	s.tables["rtb-tgw"].Routes = []cloud.Route{{Dest: tailnet.IPv4Range()}}
	s.startAll()
	s.wantLeaders(map[string]string{"rtb-tgw": ""})
	s.wantAdvertised("10.1.0.0/16", "")
}

func TestRemoteRangesComeAndGo(t *testing.T) {
	s := newRemoteSim(t)
	remote := s.remote
	s.remote = cloud.Remote{}
	s.startAll()
	s.wantAdvertised("10.1.0.0/16", "")
	s.remote = remote
	s.run(5 * time.Minute)
	leader := s.leases["rtb-tgw"].Leader
	s.wantAdvertised("10.1.0.0/16", leader)
	clear(s.unserved)

	s.noTables = true
	s.run(5 * time.Minute)
	s.wantAdvertised("10.1.0.0/16", leader)
	s.noTables = false
	s.wantUnserved(nil)

	s.remote = cloud.Remote{}
	s.run(5 * time.Minute)
	s.wantAdvertised("10.1.0.0/16", "")
	s.wantAdvertised("10.0.9.0/28", leader)
}
