//go:build acceptance

package p2config

import (
	"testing"
	"time"
)

// Pure table check of the render ordering rules. It runs no room.
func TestRenderOrderOracle(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	s := func(at, n int, marker bool) renderSample {
		return renderSample{scheduled: ms(at), at: ms(at), n: n, marker: marker}
	}
	for _, c := range []struct {
		name    string
		samples []renderSample
		ok      bool
		first   time.Duration
	}{
		{"immediately new", []renderSample{s(0, 600, true), s(250, 600, true)}, true, ms(0)},
		{"old then new", []renderSample{s(0, 100, true), s(250, 100, true), s(500, 600, true), s(750, 600, true)}, true, ms(500)},
		{"new only at the last sample", []renderSample{s(0, 100, true), s(4750, 600, true)}, true, ms(4750)},
		{"never new", []renderSample{s(0, 100, true), s(5000, 100, true)}, false, -1},
		{"flip back", []renderSample{s(0, 100, true), s(250, 600, true), s(500, 100, true)}, false, ms(250)},
		{"third length", []renderSample{s(0, 100, true), s(250, 350, true), s(500, 600, true)}, false, ms(500)},
		{"missing marker", []renderSample{s(0, 100, true), s(250, 600, false)}, false, -1},
		{"no samples", nil, false, -1},
	} {
		first, failure, trace := renderOrder(c.samples, 5*time.Second)
		if (failure == "") != c.ok || first != c.first || len(trace) != len(c.samples) {
			t.Errorf("%s: first %v failure %q trace %v, want ok=%v first=%v", c.name, first, failure, trace, c.ok, c.first)
		}
	}
}
