package controller

import (
	"errors"
	"testing"
	"time"
)

func (r *router) wantHooks(prepared, readied int) {
	r.sim.t.Helper()
	if r.prepared != prepared || r.readied != readied {
		r.sim.t.Errorf("%s: the prepare hook succeeded %d times and the ready hook %d times, want %d and %d",
			r.id, r.prepared, r.readied, prepared, readied)
	}
}

func TestHooksSucceedOnce(t *testing.T) {
	s := started(t)
	s.run(10 * time.Minute)
	for _, r := range s.routers {
		r.wantHooks(1, 1)
	}
}

func TestUnpreparedRouterDoesNotLead(t *testing.T) {
	s := newSim(t)
	s.start("a")
	s.start("b")
	s.run(3 * time.Minute)
	clear(s.unserved)

	s.hookErr = errors.New("not allowed")
	c := s.start("c")
	s.run(3 * time.Minute)
	c.wantHooks(0, 0)
	if l := s.leases["rtb-c"].Leader; l == "c" || l == "" {
		t.Errorf("rtb-c is led by %q, want a or b", l)
	}
	s.wantUnserved(nil)

	s.hookErr = nil
	s.run(3 * time.Minute)
	c.wantHooks(1, 1)
	s.wantLeaders(home)
	s.wantUnserved(map[string]int{"rtb-c": 2})
}

func TestReadyHookWaits(t *testing.T) {
	for name, tc := range map[string]struct{ breakIt, fixIt func(*sim) }{
		"for the store":    {func(s *sim) { s.storeOK = false }, func(s *sim) { s.storeOK = true }},
		"for the tailnet":  {func(s *sim) { s.routers["a"].up = false }, func(s *sim) { s.start("a") }},
		"for route tables": {func(s *sim) { s.noTables = true }, func(s *sim) { s.noTables = false }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			a := s.start("a")
			tc.breakIt(s)
			s.run(time.Minute)
			a.wantHooks(1, 0)
			tc.fixIt(s)
			s.run(time.Minute)
			a.wantHooks(1, 1)
		})
	}
}

// A leader whose daemon restarts goes on leading, whatever the hooks do.
func TestFailingHooksDoNotDeposeALeader(t *testing.T) {
	s := started(t)
	s.hookErr = errors.New("not allowed")
	s.routers["b"].startDaemon()
	s.run(3 * time.Minute)
	s.wantLeaders(home)
	s.wantUnserved(nil)
}

func TestNoHooksWhenLeaving(t *testing.T) {
	s := newSim(t)
	a := s.start("a")
	a.leaving = true
	s.run(time.Minute)
	a.wantHooks(0, 0)
}

func TestDryRunCallsNoHooks(t *testing.T) {
	s := newSim(t)
	a := s.start("a")
	a.hooks.dryRun = true
	s.run(time.Minute)
	a.wantHooks(0, 0)
}
