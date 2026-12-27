package controller

import (
	"testing"
	"time"
)

func TestTimeoutsFollowInterval(t *testing.T) {
	for _, tt := range []struct{ interval, dead, call time.Duration }{
		{time.Second, 5 * time.Second, 1500 * time.Millisecond},
		{2 * time.Second, 10 * time.Second, 3 * time.Second},
		{4 * time.Second, 20 * time.Second, 3 * time.Second},
	} {
		p := pacer{interval: tt.interval}
		if dead, call := deadAfter(p.interval), p.callTimeout(); dead != tt.dead || call != tt.call {
			t.Errorf("%s: dead after %s, call timeout %s, want %+v", tt.interval, dead, call, tt)
		}
	}
}
