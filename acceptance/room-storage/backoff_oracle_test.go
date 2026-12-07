//go:build acceptance

package p3storage

import (
	"fmt"
	"testing"
	"time"
)

func fmtSprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

// The backoff oracle and the dial grouping are pure and checked against known
// good and bad series before they are trusted on a real run.
func TestBackoffOracleTable(t *testing.T) {
	good := []time.Duration{ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(30000), ms(30000)}
	if reason := backoffViolation(good); reason != "" {
		t.Errorf("good series rejected: %s", reason)
	}
	bad := map[string][]time.Duration{
		"tight loop":        {ms(50), ms(100)},
		"old policy":        {ms(250), ms(500)},
		"first too slow":    {ms(2000), ms(4000)},
		"no doubling":       {ms(1000), ms(2000), ms(2000)},
		"never reaches cap": {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(16000)},
		"above cap":         {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(60000)},
		"drops after cap":   {ms(1000), ms(2000), ms(4000), ms(8000), ms(16000), ms(30000), ms(1000)},
	}
	for name, series := range bad {
		if backoffViolation(series) == "" {
			t.Errorf("bad series %q accepted", name)
		}
	}
}

func TestAttemptGroupingTable(t *testing.T) {
	base := time.Unix(100, 0)
	at := func(n int) time.Time { return base.Add(ms(n)) }
	// Each retry can make one or many requests. Only its observed start matters.
	for _, stamps := range [][]time.Time{
		{at(0), at(1000), at(3000)},
		{at(0), at(1), at(2), at(1000), at(1001), at(3000), at(3001), at(3002), at(3003)},
	} {
		got, _, err := groupAttempts(stamps, at(4000))
		if err != nil || len(got) != 3 || got[1].Sub(got[0]) != time.Second || got[2].Sub(got[1]) != 2*time.Second {
			t.Errorf("retry burst starts: %v %v", got, err)
		}
	}
	got, _, err := groupAttempts([]time.Time{at(0), at(1), at(1000)}, at(500))
	if err != nil || len(got) != 1 {
		t.Errorf("ignore attempts after cutoff: %v %v", got, err)
	}
	if _, _, err := groupAttempts([]time.Time{at(1000), at(0)}, at(2000)); err == nil {
		t.Error("out-of-order observation accepted")
	}
}
