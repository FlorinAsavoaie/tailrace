package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/FlorinAsavoaie/tailrace/internal/cidr"
	"github.com/FlorinAsavoaie/tailrace/internal/cloud"
	"github.com/FlorinAsavoaie/tailrace/internal/cluster"
	"github.com/FlorinAsavoaie/tailrace/internal/tailnet"
)

// The simulation runs several routers against a model of Tailscale's control
// plane, the store and a cloud network, one second at a time.
type sim struct {
	t            *testing.T
	now          time.Time
	routers      map[string]*router
	members      map[string]cluster.Member
	leases       map[string]cluster.Lease
	storeOK      bool
	sameZoneOnly bool
	filter       cidr.Filter
	refused      []netip.Prefix // what is never approved
	capacity     float64        // of the store
	noPing       bool           // the tailnet doesn't let routers ping each other
	mute         string         // a router that works but doesn't answer pings
	split        bool           // whether anybody ever advertised halves
	tables       map[string]*cloud.RouteTable
	// unserved counts the seconds in which a table's traffic went nowhere.
	unserved map[string]int
	hookErr  error // what hooks fail with
	noTables bool  // whether the route tables can't be read
	remote   cloud.Remote
}

// As measured with the real thing: the control plane takes this long to notice
// that a router is gone (it varies), and tailscaled that the control plane is.
const (
	controlNotices   = 70 * time.Second
	tailscaleNotices = 120 * time.Second
)

type router struct {
	*Controller
	sim         *sim
	id          string
	running     bool      // the daemon
	up          bool      // tailscaled
	connected   bool      // tailscaled to the control plane
	since       time.Time // when connected last changed
	joined      time.Time // when it last connected
	noApprove   bool
	reconnected bool
	prepared    int // how often the hooks succeeded since the daemon started
	readied     int

	advertised []netip.Prefix // tailscaled's preference
	announced  []netip.Prefix // what the control plane knows of it
	view       tailnet.Status
}

func newSim(t *testing.T) *sim {
	s := &sim{
		t: t, now: time.Unix(1e9, 0), storeOK: true,
		routers: map[string]*router{}, members: map[string]cluster.Member{}, leases: map[string]cluster.Lease{},
		tables: map[string]*cloud.RouteTable{}, unserved: map[string]int{},
	}
	for i, az := range []string{"a", "b", "c"} {
		s.tables["rtb-"+az] = &cloud.RouteTable{
			ID: "rtb-" + az, Zone: az,
			Subnets: []netip.Prefix{netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, byte(i), 0}), 24)},
			Routes: []cloud.Route{
				{Dest: netip.MustParsePrefix("10.0.0.0/16"), Local: true},
				{Dest: netip.MustParsePrefix("192.168.0.0/16")}, // some peering connection
			},
		}
	}
	return s
}

// start boots a router. The first letter of its ID is its zone.
func (s *sim) start(az string) *router {
	r := s.routers[az]
	if r == nil {
		r = &router{sim: s, id: az}
		s.routers[az] = r
	}
	r.up, r.connected, r.since, r.joined, r.reconnected = true, true, s.now, s.now, true
	r.startDaemon()
	return r
}

func (r *router) startDaemon() {
	r.view.Current = false
	cfg := Config{
		Node:         cloud.Node{ID: r.id, Zone: r.id[:1], NextHop: "eni-" + r.id},
		Filter:       r.sim.filter,
		Destinations: []netip.Prefix{tailnet.IPv4Range()},
		SameZoneOnly: r.sim.sameZoneOnly,
	}
	r.Controller = New(cfg, r.sim, r, r, hooks{r}, slog.New(slog.NewTextHandler(r, nil)))
	r.routes.background = func(f func()) { f() }
	r.hooks.background = func(f func()) { f() }
	r.prepared, r.readied = 0, 0
	r.pace.capacity = r.sim.capacity
	r.running = true
}

func (r *router) crash()  { r.running, r.up, r.connected, r.since = false, false, false, r.sim.now }
func (r *router) cutOff() { r.connected, r.since = false, r.sim.now }
func (r *router) heal() {
	r.connected, r.since, r.joined, r.reconnected = true, r.sim.now, r.sim.now, true
}

func (r *router) Write(b []byte) (int, error) {
	r.sim.t.Logf("%4ds %s: %s", r.sim.now.Unix()-1e9, r.id, b[len("time=2001-09-09T03:46:40.000+02:00 "):len(b)-1])
	return len(b), nil
}

// controlOnline is whether the control plane believes that r is connected.
func (r *router) controlOnline() bool {
	return r.connected || !r.since.IsZero() && r.sim.now.Sub(r.since) < controlNotices
}

func (s *sim) refuses(p netip.Prefix) bool { return slices.ContainsFunc(s.refused, p.Overlaps) }

func (s *sim) primary(p netip.Prefix) *router {
	var best *router
	for _, r := range s.routers {
		if r.controlOnline() && !r.noApprove && !s.refuses(p) && slices.Contains(r.announced, p) && (best == nil || r.joined.Before(best.joined) || r.joined.Equal(best.joined) && r.id < best.id) {
			best = r
		}
	}
	return best
}

// sync lets the control plane talk to all connected routers.
func (s *sim) sync() {
	for _, r := range s.routers {
		if r.connected {
			r.announced = r.advertised
		}
	}
	for _, r := range s.routers {
		if !r.connected {
			continue
		}
		view := tailnet.Status{Addr: r.id}
		for _, p := range r.announced {
			if !r.noApprove && !s.refuses(p) {
				view.Approved = append(view.Approved, p)
			}
			if s.primary(p) == r {
				view.Primary = append(view.Primary, p)
			}
		}
		// The daemon only hears of changes, and of the state on connecting.
		view.Current = r.view.Current || r.reconnected ||
			!slices.Equal(view.Primary, r.view.Primary) || !slices.Equal(view.Approved, r.view.Approved)
		r.view, r.reconnected = view, false
	}
}

func (s *sim) run(d time.Duration) {
	for end := s.now.Add(d); s.now.Before(end); s.now = s.now.Add(time.Second) {
		s.sync()
		for _, r := range s.routers {
			if r.running {
				r.reach.Round(s.t.Context())
			}
		}
		for i, id := range slices.Sorted(maps.Keys(s.routers)) {
			r := s.routers[id]
			if !r.running || (s.now.Unix()+int64(i))%int64(math.Ceil(r.pace.interval.Seconds())) != 0 {
				continue
			}
			r.tick(s.t.Context(), s.now.Add(time.Duration(i)*time.Millisecond))
			select {
			case res := <-r.routes.done:
				r.finishSync(res, s.now)
			default:
			}
			select {
			case res := <-r.hooks.done:
				r.hooks.finish(res, s.now)
			default:
			}
			if r.leaving && r.left {
				delete(s.members, r.id)
				r.crash()
			}
		}
		s.sync()
		for id, t := range s.tables {
			if !s.serves(t, t.Subnets[0]) {
				s.unserved[id]++
			}
		}
		if len(s.remote.Tables) == 1 && !s.serves(s.tables[s.remote.Tables[0]], s.remote.Ranges[0]) {
			s.unserved["remote"]++
		}
	}
}

// serves reports whether the router that gets the traffic for p also gets the
// answers, which go through t.
func (s *sim) serves(t *cloud.RouteTable, p netip.Prefix) bool {
	r := s.primary(p)
	if h := s.primary(tailnet.Halves([]netip.Prefix{p})[0]); h != nil {
		r = h // more specific
	}
	route, ok := t.Route(tailnet.IPv4Range())
	return r != nil && r.connected && ok && route.NextHop == "eni-"+r.id
}

func (s *sim) wantLeaders(want map[string]string) {
	s.t.Helper()
	for table, leader := range want {
		if got := s.leases[table].Leader; got != leader {
			s.t.Errorf("%s is led by %q, want %q", table, got, leader)
		}
	}
}

// wantUnserved checks that no table was unserved for longer than allowed since
// the last call. Tables not mentioned must not have been unserved at all.
func (s *sim) wantUnserved(allowed map[string]int) {
	s.t.Helper()
	for table, n := range s.unserved {
		if n > allowed[table] {
			s.t.Errorf("%s was unserved for %ds, want at most %ds", table, n, allowed[table])
		}
	}
	clear(s.unserved)
}

var home = map[string]string{"rtb-a": "a", "rtb-b": "b", "rtb-c": "c"}

func started(t *testing.T) *sim {
	s := newSim(t)
	for _, az := range []string{"a", "b", "c"} {
		s.start(az)
	}
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	clear(s.unserved)
	return s
}

// Tailscale.

func (r *router) Status(context.Context) (tailnet.Status, error) {
	if !r.up || !r.connected && r.sim.now.Sub(r.since) >= tailscaleNotices {
		r.view.Current = false
		return tailnet.Status{}, errors.New("not connected")
	}
	return r.view, nil
}
func (r *router) Doubt() { r.view.Current = false }
func (r *router) PeerOffline(_ context.Context, addr string) bool {
	return r.connected && !r.sim.routers[addr].controlOnline()
}
func (r *router) Ping(_ context.Context, addr string) error {
	if p := r.sim.routers[addr]; r.sim.noPing || addr == r.sim.mute || !r.connected || p == nil || !p.connected {
		return errors.New("no answer")
	}
	return nil
}
func (r *router) AdvertisedRoutes(context.Context) ([]netip.Prefix, error) { return r.advertised, nil }
func (r *router) Advertise(_ context.Context, routes []netip.Prefix) error {
	r.advertised = slices.Clone(routes)
	r.sim.split = r.sim.split || slices.ContainsFunc(routes, func(p netip.Prefix) bool { return p.Bits() == 25 })
	return nil
}

// Store.

func (r *router) Heartbeat(_ context.Context, m cluster.Member) error {
	if !r.sim.storeOK {
		return errors.New("store is down")
	}
	r.sim.members[m.ID] = m
	return nil
}
func (r *router) Capacity(context.Context) (float64, error) { return r.sim.capacity, nil }
func (r *router) Leave(context.Context, string) error       { return nil }
func (r *router) Load(context.Context) ([]cluster.Member, map[string]cluster.Lease, error) {
	if !r.sim.storeOK {
		return nil, nil, errors.New("store is down")
	}
	return slices.Collect(maps.Values(r.sim.members)), maps.Clone(r.sim.leases), nil
}
func (r *router) SetLease(_ context.Context, l cluster.Lease) (bool, error) {
	if r.sim.leases[l.Table].Term != l.Term-1 {
		return false, nil
	}
	r.sim.leases[l.Table] = l
	return true, nil
}

// Hooks.

type hooks struct{ r *router }

func (h hooks) Prepare(context.Context) error {
	if h.r.sim.hookErr == nil {
		h.r.prepared++
	}
	return h.r.sim.hookErr
}

func (h hooks) Ready(context.Context) error {
	if !h.r.sim.members[h.r.id].Ready {
		h.r.sim.t.Errorf("%s calls the ready hook, but the others don't know that it is", h.r.id)
	}
	if h.r.sim.hookErr == nil {
		h.r.readied++
	}
	return h.r.sim.hookErr
}

// Network.

func (s *sim) RouteTables(context.Context) ([]cloud.RouteTable, cloud.Remote, error) {
	if s.noTables {
		return nil, cloud.Remote{}, errors.New("cloud is down")
	}
	var out []cloud.RouteTable
	for _, t := range s.tables {
		c := *t
		c.Routes = slices.Clone(t.Routes)
		out = append(out, c)
	}
	return out, s.remote, nil
}
func (s *sim) SetRoute(_ context.Context, table cloud.RouteTable, dest netip.Prefix, nextHop string) error {
	t := s.tables[table.ID]
	for i := range t.Routes {
		if t.Routes[i].Dest == dest {
			t.Routes[i].NextHop = nextHop
			return nil
		}
	}
	t.Routes = append(t.Routes, cloud.Route{Dest: dest, NextHop: nextHop})
	return nil
}

func TestEachServesItsZone(t *testing.T) {
	s := started(t)
	secondaryOf := map[string]int{}
	for table, l := range s.leases {
		if l.Secondary == l.Leader {
			t.Errorf("%s has its leader as secondary", table)
		}
		secondaryOf[l.Secondary]++
	}
	for _, az := range []string{"a", "b", "c"} {
		if secondaryOf[az] != 1 {
			t.Errorf("%s is secondary for %d tables, want 1", az, secondaryOf[az])
		}
		if want := s.tables["rtb-"+az].Subnets; !slices.Equal(s.routers[az].advertised, want) {
			t.Errorf("%s advertises %v, want only %v", az, s.routers[az].advertised, want)
		}
	}
	terms := maps.Clone(s.leases)
	s.run(10 * time.Minute)
	if !maps.Equal(terms, s.leases) {
		t.Error("leases changed without a reason")
	}
	s.wantUnserved(nil)
}

func TestLeasesAreRenewed(t *testing.T) {
	s := started(t)
	gone := s.leases["rtb-c"]
	delete(s.tables, "rtb-c")
	// As stored by a version that doesn't let leases expire.
	old := s.leases["rtb-b"]
	old.Expires = time.Time{}
	s.leases["rtb-b"] = old
	before := maps.Clone(s.leases)
	s.run(5 * time.Second)
	if l := s.leases["rtb-b"]; l.Expires.IsZero() {
		t.Error("a lease without an expiry was not renewed")
	}
	for range 13 {
		s.run(time.Hour)
		for _, id := range []string{"rtb-a", "rtb-b"} {
			if left := s.leases[id].Expires.Sub(s.now); left < leaseExpiry-leaseRenewal-time.Minute {
				t.Errorf("the lease of %s expires in %v", id, left)
			}
		}
	}
	// Every 6 hours, and rtb-b once more in the beginning.
	for id, want := range map[string]int64{"rtb-a": 2, "rtb-b": 3} {
		if got := s.leases[id].Term - before[id].Term; got != want {
			t.Errorf("the lease of %s was written %d times, want %d", id, got, want)
		}
	}
	if s.leases["rtb-c"] != gone {
		t.Error("the lease of a deleted route table was renewed")
	}
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "b"})
	s.wantUnserved(nil)
}

func TestDeletedLeasesAreTakenAgain(t *testing.T) {
	s := started(t)
	clear(s.leases)
	s.run(5 * time.Second)
	s.wantLeaders(home)
	for id, r := range s.routers {
		if r.readiness.fenced {
			t.Errorf("%s thinks that it was replaced", id)
		}
	}
	s.wantUnserved(nil)
}

func TestFirstRouterServesAllUntilOthersJoin(t *testing.T) {
	s := newSim(t)
	s.start("b")
	s.run(time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "b", "rtb-b": "b", "rtb-c": "b"})
	clear(s.unserved)
	s.start("a")
	s.start("c")
	s.run(2 * time.Minute)
	s.wantLeaders(home)
	s.wantUnserved(map[string]int{"rtb-a": 2, "rtb-c": 2})
}

func TestShutdownHandsOver(t *testing.T) {
	s := started(t)
	a := s.routers["a"]
	secondary := s.leases["rtb-a"].Secondary
	a.leaving = true
	s.run(20 * time.Second)
	if a.running {
		t.Error("a did not finish handing over")
	}
	s.wantLeaders(map[string]string{"rtb-a": secondary, "rtb-b": "b", "rtb-c": "c"})
	s.wantUnserved(map[string]int{"rtb-a": 2})
	if s.split {
		t.Error("halves were advertised, which disturbs clients without need")
	}
	s.run(5 * time.Minute)
	s.wantUnserved(nil)

	s.start("a")
	s.run(5 * time.Minute)
	s.wantLeaders(home)
	s.wantUnserved(map[string]int{"rtb-a": 2})
}

func TestCrash(t *testing.T) {
	s := started(t)
	secondary := s.leases["rtb-b"].Secondary
	s.routers["b"].crash()
	s.run(time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": secondary, "rtb-c": "c"})
	s.wantUnserved(map[string]int{"rtb-b": 8})

	// The stand-in fails as well.
	s.routers[secondary].crash()
	s.run(time.Minute)
	last := "a"
	if secondary == "a" {
		last = "c"
	}
	s.wantLeaders(map[string]string{"rtb-a": last, "rtb-b": last, "rtb-c": last})
	s.wantUnserved(map[string]int{"rtb-b": 75, home2(secondary): 75})
}

func home2(az string) string { return "rtb-" + az }

func TestCutOffRouterDoesNotInterfere(t *testing.T) {
	for _, d := range []time.Duration{20 * time.Second, 40 * time.Second, 100 * time.Second, 5 * time.Minute} {
		t.Run(d.String(), func(t *testing.T) {
			s := started(t)
			a := s.routers["a"]
			a.cutOff() // but its daemon and AWS work
			s.run(20 * time.Second)
			s.wantUnserved(map[string]int{"rtb-a": 8})
			s.run(d - 20*time.Second)
			if s.leases["rtb-a"].Leader == "a" {
				t.Error("a still leads")
			}
			s.wantUnserved(nil)
			a.heal()
			s.run(5 * time.Minute)
			s.wantLeaders(home)
			s.wantUnserved(map[string]int{"rtb-a": 2})
		})
	}
}

func TestTailscaleDown(t *testing.T) {
	s := started(t)
	c := s.routers["c"]
	c.up = false
	c.cutOff()
	s.run(2 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-c": "a"})
	s.wantUnserved(map[string]int{"rtb-c": 5})
	if got := s.routers["a"].advertised; len(got) != 2 {
		t.Errorf("a advertises %v, want no halves any more", got)
	}
	s.start("c")
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	s.wantUnserved(map[string]int{"rtb-c": 2})
}

// With two routers there is no majority, so Tailscale has to notice.
func TestTwoRoutersWaitForTailscale(t *testing.T) {
	s := newSim(t)
	s.start("a")
	s.start("b")
	s.run(3 * time.Minute)
	before := maps.Clone(s.leases)
	s.routers["b"].cutOff()
	s.run(controlNotices - 10*time.Second)
	if !maps.Equal(before, s.leases) {
		t.Errorf("leases changed from %v to %v without a majority", before, s.leases)
	}
	s.run(time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "a", "rtb-c": "a"})
}

func TestAllCutOffFromEachOtherChangesNothing(t *testing.T) {
	s := started(t)
	before := maps.Clone(s.leases)
	s.noPing = true
	s.run(5 * time.Minute)
	if !maps.Equal(before, s.leases) {
		t.Errorf("leases changed from %v to %v", before, s.leases)
	}
	s.wantUnserved(nil)
}

func TestRouterThatNeverAnsweredCounts(t *testing.T) {
	s := newSim(t)
	s.mute = "b"
	for _, az := range []string{"a", "b", "c"} {
		s.start(az)
	}
	s.run(5 * time.Minute)
	s.wantLeaders(home)
}

func TestWithoutPingsTailscaleDecides(t *testing.T) {
	s := newSim(t)
	s.noPing = true
	for _, az := range []string{"a", "b", "c"} {
		s.start(az)
	}
	s.run(5 * time.Minute)
	s.wantLeaders(home)
	s.routers["b"].cutOff()
	s.run(controlNotices - 10*time.Second)
	s.wantLeaders(home)
	s.run(time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "c", "rtb-c": "c"})
}

func TestRestartWhileStandingIn(t *testing.T) {
	s := started(t)
	s.routers["b"].cutOff()
	s.run(20 * time.Second)
	c := s.routers["c"]
	if len(c.advertised) != 4 {
		t.Fatalf("c advertises %v, want two subnets and two halves", c.advertised)
	}
	clear(s.unserved)
	c.startDaemon()
	s.run(3 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-b": "c"})
	s.wantUnserved(nil)
	if len(c.advertised) != 2 {
		t.Errorf("c advertises %v, want no halves any more", c.advertised)
	}
}

func TestStoreOutageChangesNothing(t *testing.T) {
	s := started(t)
	before := maps.Clone(s.leases)
	s.storeOK = false
	s.run(5 * time.Minute)
	s.storeOK = true
	s.run(5 * time.Minute)
	if !maps.Equal(before, s.leases) {
		t.Errorf("leases changed from %v to %v", before, s.leases)
	}
	s.wantUnserved(nil)
}

func TestDaemonRestartChangesNothing(t *testing.T) {
	s := started(t)
	before := maps.Clone(s.leases)
	for _, r := range s.routers { // all at once, like a deployment
		r.running = false
	}
	s.run(5 * time.Second)
	for _, r := range s.routers {
		r.startDaemon()
	}
	s.run(5 * time.Minute)
	for table, l := range s.leases {
		if l.Leader != before[table].Leader {
			t.Errorf("%s moved from %s to %s", table, before[table].Leader, l.Leader)
		}
	}
	s.wantUnserved(nil)
}

func TestUnapprovedRouterDoesNotBlock(t *testing.T) {
	s := newSim(t)
	s.start("a").noApprove = true
	s.start("b")
	s.start("c")
	s.run(3 * time.Minute)
	if l := s.leases["rtb-a"].Leader; l != "b" && l != "c" {
		t.Errorf("rtb-a is led by %q, want another router than its own", l)
	}
	clear(s.unserved)
	s.routers["a"].noApprove = false
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	s.wantUnserved(map[string]int{"rtb-a": 2})
}

func TestExitNodeIsPreserved(t *testing.T) {
	s := newSim(t)
	all := netip.MustParsePrefix("0.0.0.0/0")
	s.start("a").advertised = []netip.Prefix{all, netip.MustParsePrefix("172.31.0.0/16")}
	s.run(time.Minute)
	got := s.routers["a"].advertised
	if !slices.Contains(got, all) || len(got) != 4 {
		t.Errorf("advertises %v, want the exit route and three subnets", got)
	}
}

func TestSubnetsInTailscalesRangesAreNotServed(t *testing.T) {
	s := newSim(t)
	table := s.tables["rtb-a"]
	want := slices.Clone(table.Subnets)
	table.Subnets = append(table.Subnets, netip.MustParsePrefix("100.64.1.0/24"), netip.MustParsePrefix("fd7a:115c:a1e0:1::/64"))
	s.start("a")
	s.start("b")
	s.start("c")
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	if got := s.routers["a"].advertised; !slices.Equal(got, want) {
		t.Errorf("a advertises %v, want %v", got, want)
	}
}

func TestForeignRoutesAreLeftAlone(t *testing.T) {
	for name, foreign := range map[string]cloud.Route{
		"local":           {Dest: tailnet.IPv4Range(), Local: true},
		"transit gateway": {Dest: tailnet.IPv4Range()},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			s.tables["rtb-a"].Routes = []cloud.Route{foreign}
			a := s.start("a")
			s.run(time.Minute)
			if got := s.tables["rtb-a"].Routes[0]; got != foreign {
				t.Errorf("route was replaced by %+v", got)
			}
			if tailnet.ContainsAll(a.advertised, s.tables["rtb-a"].Subnets) {
				t.Error("a advertises subnets whose answers it won't get")
			}
			s.wantLeaders(map[string]string{"rtb-a": "", "rtb-b": "a", "rtb-c": "a"})
		})
	}
}

func TestDeadRouteIsReplaced(t *testing.T) {
	s := newSim(t)
	s.tables["rtb-a"].Routes = []cloud.Route{{Dest: tailnet.IPv4Range(), Dead: true}}
	s.start("a")
	s.run(time.Minute)
	if got := s.tables["rtb-a"].Routes[0].NextHop; got != "eni-a" {
		t.Errorf("next hop = %q, want eni-a", got)
	}
}

func TestFilter(t *testing.T) {
	s := newSim(t)
	s.filter = cidr.Filter{
		Include: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/23")}, // a and b
		Exclude: []netip.Prefix{netip.MustParsePrefix("10.0.1.0/25")}, // half of b
	}
	for _, id := range []string{"a", "b", "c"} {
		s.start(id)
	}
	s.run(3 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "b", "rtb-c": ""})
	if got, want := s.routers["b"].advertised, []netip.Prefix{netip.MustParsePrefix("10.0.1.128/25")}; !slices.Equal(got, want) {
		t.Errorf("b advertises %v, want %v", got, want)
	}
	if got := s.tables["rtb-c"].Routes; len(got) != 2 {
		t.Errorf("rtb-c has routes %+v, want them untouched", got)
	}
}

// One subnet without approval must neither keep the others in its route table
// from being served, nor slow down taking them over.
func TestPartlyApprovedTable(t *testing.T) {
	s := newSim(t)
	bad := netip.MustParsePrefix("10.0.99.0/24")
	s.refused = []netip.Prefix{bad}
	s.tables["rtb-b"].Subnets = append(s.tables["rtb-b"].Subnets, bad)
	for _, id := range []string{"a", "b", "c"} {
		s.start(id)
	}
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	clear(s.unserved)
	secondary := s.leases["rtb-b"].Secondary
	s.routers["b"].crash()
	s.run(3 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-b": secondary})
	s.wantUnserved(map[string]int{"rtb-b": 8})
	if got := s.routers[secondary].advertised; len(got) != 3 {
		t.Errorf("%s advertises %v, want no halves any more", secondary, got)
	}
}

func TestRouteTablesComeAndGo(t *testing.T) {
	s := started(t)
	c := s.tables["rtb-c"]
	delete(s.tables, "rtb-c")
	s.run(5 * time.Minute)
	if got := s.routers["c"].advertised; len(got) != 0 {
		t.Errorf("c advertises %v for a route table that is gone", got)
	}
	s.tables["rtb-c"] = c
	s.run(5 * time.Minute)
	s.wantLeaders(home)
	clear(s.unserved)
	s.run(time.Minute)
	s.wantUnserved(nil)
}

func startedSameZoneOnly(t *testing.T, ids ...string) *sim {
	s := newSim(t)
	s.sameZoneOnly = true
	for _, id := range ids {
		s.start(id)
	}
	s.run(3 * time.Minute)
	clear(s.unserved)
	return s
}

// wantOwnZoneOnly checks that no router advertises another zone's subnets.
func (s *sim) wantOwnZoneOnly() {
	s.t.Helper()
	for id, r := range s.routers {
		own := s.tables["rtb-"+id[:1]].Subnets
		own = slices.Concat(own, tailnet.Halves(own))
		if !tailnet.ContainsAll(own, r.advertised) {
			s.t.Errorf("%s advertises %v, want nothing but %v", id, r.advertised, own)
		}
	}
}

func TestSameZoneOnlyLoneRouterIsNotReplaced(t *testing.T) {
	s := startedSameZoneOnly(t, "a", "b", "c")
	s.wantLeaders(home)
	for table, l := range s.leases {
		if l.Secondary != "" {
			t.Errorf("%s has secondary %q, want none", table, l.Secondary)
		}
	}
	s.routers["b"].crash()
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	s.wantOwnZoneOnly()
	s.wantUnserved(map[string]int{"rtb-b": 180})
	s.start("b")
	s.run(time.Minute)
	s.wantUnserved(map[string]int{"rtb-b": 5})
}

func TestSameZoneOnlyFailsOverWithinZone(t *testing.T) {
	s := startedSameZoneOnly(t, "a", "a2", "b", "c")
	first := s.leases["rtb-a"]
	if first.Leader[:1] != "a" || first.Secondary == "" || first.Secondary[:1] != "a" {
		t.Fatalf("lease = %+v, want both routers of zone a", first)
	}
	s.routers[first.Leader].crash()
	s.run(3 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": first.Secondary, "rtb-b": "b", "rtb-c": "c"})
	s.wantOwnZoneOnly()
	s.wantUnserved(map[string]int{"rtb-a": 8})
	s.start(first.Leader)
	s.run(3 * time.Minute)
	s.wantUnserved(nil)
	s.routers[first.Secondary].leaving = true
	s.run(20 * time.Second)
	s.wantLeaders(map[string]string{"rtb-a": first.Leader})
	s.wantUnserved(map[string]int{"rtb-a": 2})
}

func TestSameZoneOnlyLoneRouterShutsDownPromptly(t *testing.T) {
	s := startedSameZoneOnly(t, "a", "b", "c")
	s.routers["a"].leaving = true
	s.run(4 * time.Second)
	if s.routers["a"].running {
		t.Error("a waits although nobody can take over")
	}
}

func TestSameZoneOnlyTurnedOnWhileStandingIn(t *testing.T) {
	for _, homeIsBack := range []bool{true, false} {
		t.Run(fmt.Sprintf("home=%v", homeIsBack), func(t *testing.T) {
			s := started(t)
			s.routers["b"].crash()
			s.run(3 * time.Minute)
			if homeIsBack {
				s.start("b")
				s.run(5 * time.Second)
			}
			if s.leases["rtb-b"].Leader == "b" {
				t.Fatal("nobody stands in for b")
			}
			clear(s.unserved)
			s.sameZoneOnly = true
			for _, r := range s.routers {
				if r.running {
					r.startDaemon()
				}
			}
			s.run(2 * time.Minute)
			s.wantOwnZoneOnly()
			if homeIsBack {
				s.wantLeaders(home)
				s.wantUnserved(map[string]int{"rtb-b": 2})
				return
			}
			clear(s.unserved)
			s.start("b")
			s.run(time.Minute)
			s.wantLeaders(home)
			s.wantUnserved(map[string]int{"rtb-b": 8})
		})
	}
}

func TestSameZoneOnlyLeavesMixedTablesAlone(t *testing.T) {
	s := newSim(t)
	s.sameZoneOnly = true
	s.tables["rtb-c"].Zone = ""
	for _, id := range []string{"a", "b", "c"} {
		s.start(id)
	}
	s.run(3 * time.Minute)
	s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "b", "rtb-c": ""})
	if got := s.routers["c"].advertised; len(got) != 0 {
		t.Errorf("c advertises %v, want nothing", got)
	}
}

func TestFailoverAtEveryPace(t *testing.T) {
	for _, tt := range []struct {
		capacity float64
		interval time.Duration
		alone    int // seconds until the last router has replaced another
	}{
		{1, 4 * time.Second, 30},
		{2, 2 * time.Second, 15},
		{4, time.Second, 10},
	} {
		t.Run(tt.interval.String(), func(t *testing.T) {
			s := newSim(t)
			s.capacity = tt.capacity
			for _, id := range []string{"a", "b", "c"} {
				s.start(id)
			}
			s.run(3 * time.Minute)
			s.wantLeaders(home)
			if got := s.routers["a"].pace.interval; got != tt.interval {
				t.Errorf("interval = %s, want %s", got, tt.interval)
			}
			clear(s.unserved)
			before := maps.Clone(s.leases)
			s.run(10 * time.Minute)
			if !maps.Equal(before, s.leases) {
				t.Errorf("leases changed from %v to %v without a reason", before, s.leases)
			}
			s.wantUnserved(nil)

			s.routers["b"].leaving = true
			s.run(20 * time.Second)
			if s.routers["b"].running {
				t.Error("b did not finish handing over")
			}
			s.wantUnserved(map[string]int{"rtb-b": 4})
			s.start("b")
			s.run(3 * time.Minute)
			s.wantLeaders(home)
			s.wantUnserved(map[string]int{"rtb-b": 4})

			s.routers["b"].crash() // the others agree on that by pings
			s.run(time.Minute)
			s.wantUnserved(map[string]int{"rtb-b": 12})
			s.routers["c"].crash() // now only the missing heartbeat tells
			s.run(time.Minute)
			s.wantLeaders(map[string]string{"rtb-a": "a", "rtb-b": "a", "rtb-c": "a"})
			s.wantUnserved(map[string]int{"rtb-b": tt.alone, "rtb-c": tt.alone})
		})
	}
}

func TestRoutersOfDifferentPaceTolerateEachOther(t *testing.T) {
	s := newSim(t)
	for i, id := range []string{"a", "b", "c"} {
		s.start(id).pace.capacity = []float64{4, 1, 2}[i]
	}
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	before := maps.Clone(s.leases)
	clear(s.unserved)
	s.run(10 * time.Minute)
	if !maps.Equal(before, s.leases) {
		t.Errorf("leases changed from %v to %v", before, s.leases)
	}
	s.wantUnserved(nil)
}
