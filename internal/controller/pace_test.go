package controller

import (
	"testing"
	"time"
)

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
