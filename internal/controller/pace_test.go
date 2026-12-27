package controller

import (
	"testing"
	"time"
)

func TestPaceFollowsCapacity(t *testing.T) {
	for _, tt := range []struct {
		capacity float64
		routers  int
		want     time.Duration
		tight    bool
	}{
		{0, 3, 2 * time.Second, false}, // no limit
		{1, 3, 4 * time.Second, false},
		{2, 3, 2 * time.Second, false},
		{3, 3, 1333 * time.Millisecond, false},
		{4, 3, time.Second, false},
		{100, 3, time.Second, false},
		{1, 1, 1333 * time.Millisecond, false},
		{1, 4, 4 * time.Second, true},
	} {
		p := newPacer()
		p.capacity = tt.capacity
		err := p.adapt(tt.routers)
		if p.interval != tt.want || p.tight != tt.tight || (err != nil) != tt.tight {
			t.Errorf("%+v: interval = %s, tight = %v, err = %v", tt, p.interval, p.tight, err)
		}
	}
}

func TestPaceBacksOff(t *testing.T) {
	p := newPacer()
	start := time.Unix(1e9, 0)
	// checkIns counts them for a while, starting after the given time.
	checkIns := func(after, d time.Duration, lost ...string) int {
		n := 0
		for now := start.Add(after); now.Before(start.Add(after + d)); n++ {
			now = now.Add(p.wait(lost, now))
		}
		return n
	}
	if got := checkIns(0, 10*time.Second); got != 5 {
		t.Errorf("%d check-ins in 10 normal seconds, want 5", got)
	}
	if got := checkIns(10*time.Second, 10*time.Second, "b"); got != 20 {
		t.Errorf("%d check-ins in the first 10 seconds without b, want 20", got)
	}
	if got := checkIns(20*time.Second, 10*time.Minute, "b"); got != 300 {
		t.Errorf("%d check-ins in the next 10 minutes, want 300", got)
	}
	// It comes back, and is lost again and again.
	p.wait(nil, start.Add(620*time.Second))
	if got := p.wait([]string{"b"}, start.Add(630*time.Second)); got != 500*time.Millisecond {
		t.Errorf("wait = %s after losing b anew, want 500ms", got)
	}
	p.wait(nil, start.Add(635*time.Second))
	if got := p.wait([]string{"b"}, start.Add(645*time.Second)); got != 2*time.Second {
		t.Errorf("wait = %s when b was lost just before, want 2s", got)
	}
	p.tight = true
	if got := p.wait([]string{"c"}, start.Add(time.Hour)); got != 2*time.Second {
		t.Errorf("wait = %s without capacity to spare, want 2s", got)
	}
}

func TestTimeoutsFollowInterval(t *testing.T) {
	for _, tt := range []struct{ interval, dead, call, hurried time.Duration }{
		{time.Second, 5 * time.Second, 1500 * time.Millisecond, 250 * time.Millisecond},
		{2 * time.Second, 10 * time.Second, 3 * time.Second, 500 * time.Millisecond},
		{4 * time.Second, 20 * time.Second, 3 * time.Second, time.Second},
	} {
		p := pacer{interval: tt.interval}
		if dead, call, hurried := deadAfter(p.interval), p.callTimeout(), p.hurried(); dead != tt.dead || call != tt.call || hurried != tt.hurried {
			t.Errorf("%s: dead after %s, call timeout %s, hurried %s, want %+v", tt.interval, dead, call, hurried, tt)
		}
	}
}
