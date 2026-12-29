package resources

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestResourceMeasurePartitionsTrees(t *testing.T) {
	identity := func(pid int) localruntime.ProcessIdentity {
		return localruntime.ProcessIdentity{PID: pid, Started: uint64(pid + 100)}
	}
	proc := func(pid, parent int, rss uint64) entry {
		return entry{
			parent:   parent,
			identity: identity(pid),
			identify: func() (localruntime.ProcessIdentity, error) { return identity(pid), nil },
			times:    func(context.Context) (float64, error) { return 5, nil },
			memory:   func(context.Context) (uint64, error) { return rss, nil },
		}
	}
	first := map[int]entry{
		1: proc(1, 0, 1), 2: proc(2, 1, 2), 3: proc(3, 2, 3), 4: proc(4, 2, 4),
		5: proc(5, 4, 5), 6: proc(6, 1, 6), 7: proc(7, 4, 7), 8: proc(8, 4, 8),
		9: proc(9, 2, 9), 10: proc(10, 2, 10), 12: proc(12, 2, 12),
		13: proc(13, 2, 13), 14: proc(14, 13, 14),
	}
	blockedWorker := first[13]
	blockedWorker.times = func(context.Context) (float64, error) { return 0, os.ErrPermission }
	first[13] = blockedWorker
	last := map[int]entry{}
	for pid, p := range first {
		last[pid] = p
	}
	last[11] = proc(11, 4, 11)
	delete(last, 7)
	unreadable := last[8]
	unreadable.memory = func(context.Context) (uint64, error) { return 0, os.ErrPermission }
	last[8] = unreadable
	ended := last[9]
	ended.times = func(context.Context) (float64, error) { return 0, os.ErrNotExist }
	last[9] = ended
	reused := last[10]
	reused.identity.Started = 999
	reused.identify = func() (localruntime.ProcessIdentity, error) { return reused.identity, nil }
	last[10] = reused
	reusedWorker := last[12]
	reusedWorker.parent = 1
	reusedWorker.identity.Started = 999
	reusedWorker.identify = func() (localruntime.ProcessIdentity, error) { return reusedWorker.identity, nil }
	last[12] = reusedWorker
	tables := []map[int]entry{first, last}
	actual, err := measure(context.Background(), []Target{
		{Kind: "room", Process: identity(1)},
		{Kind: "plugin", PluginID: "plugin", Process: identity(2)},
		{Kind: "worker", MemberID: "worker", Process: identity(4)},
		{Kind: "worker", MemberID: "stale", Process: localruntime.ProcessIdentity{PID: 3, Started: 999}},
		{Kind: "worker", MemberID: "stopped"},
		{Kind: "worker", MemberID: "unreadable", Process: identity(9)},
		{Kind: "worker", MemberID: "reused", Process: identity(12)},
		{Kind: "worker", MemberID: "blocked", Process: identity(13)},
	}, func(context.Context) (map[int]entry, error) {
		result := tables[0]
		tables = tables[1:]
		return result, nil
	}, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct {
		state  string
		memory uint64
		count  int
	}{
		{"measured", 1, 1},
		{"measured", 15, 3},
		{"measured", 20, 3},
		{"not_running", 0, 0},
		{"not_running", 0, 0},
		{"unavailable", 0, 0},
		{"not_running", 0, 0},
		{"unavailable", 0, 0},
	} {
		got := actual.Groups[i]
		if got.State != want.state {
			t.Fatalf("group %d state=%s, want %s (%s)", i, got.State, want.state, got.Reason)
		}
		if got.State == "measured" {
			if got.MemoryBytes == nil || *got.MemoryBytes != want.memory || got.Processes == nil || *got.Processes != want.count || got.CPUPercent == nil || *got.CPUPercent != 0 {
				t.Fatalf("group %d memory, process count or CPU doesn't match %+v: %+v", i, want, got)
			}
		} else if got.MemoryBytes != nil || got.Processes != nil || got.CPUPercent != nil || (got.State == "unavailable" && got.Reason == "") {
			t.Fatalf("group %d published invalid fields: %+v", i, got)
		}
	}
}

func TestResourceMeasurePropagatesTableFailure(t *testing.T) {
	failure := errors.New("process table unreadable")
	_, err := measure(context.Background(), nil, func(context.Context) (map[int]entry, error) { return nil, failure }, time.Millisecond)
	var tableErr *ProcessTableError
	if !errors.As(err, &tableErr) || !errors.Is(err, failure) {
		t.Fatalf("measure error=%v", err)
	}
}

func TestResourceCPUUsesOnlyObservedMatchingIdentity(t *testing.T) {
	first := observation{identity: localruntime.ProcessIdentity{PID: 3, Started: 4}, cpu: 10}
	last := observation{identity: first.identity, cpu: 11.25}
	if used := cpuDelta(first, last); used != 1.25 {
		t.Fatalf("used=%v", used)
	}
	last.identity.Started++
	if used := cpuDelta(first, last); used != 0 {
		t.Fatalf("reused PID counted %v", used)
	}
}

func TestResourceCPUIsRoundedShareOfMachine(t *testing.T) {
	for _, test := range []struct{ used, want float64 }{
		{1, 12.5}, {0.01, 0.1}, {9, 100},
	} {
		if got := cpuPercent(test.used, time.Second, 8); got != test.want {
			t.Fatalf("%v CPU seconds with eight logical CPUs = %v%%, want %v%%", test.used, got, test.want)
		}
	}
}

func TestResourceAncestryRejectsReusedPID(t *testing.T) {
	identity := localruntime.ProcessIdentity{PID: 2, Started: 101}
	identify := func() (localruntime.ProcessIdentity, error) { return identity, nil }
	_, err := (entry{
		identity: localruntime.ProcessIdentity{PID: 2, Started: 100},
		identify: identify,
		times:    func(context.Context) (float64, error) { return 1, nil },
	}).observe(t.Context())
	if !errors.Is(err, errChangedIdentity) {
		t.Fatalf("accepted a replacement after ancestry was read: %v", err)
	}
	table := map[int]entry{
		1: {identity: localruntime.ProcessIdentity{PID: 1, Started: 102}},
		2: {identity: identity, parent: 1},
	}
	if group := groupFor(2, table, map[int]int{1: 0}, []Target{{Kind: "plugin"}}); group != -1 {
		t.Fatalf("accepted a parent newer than its child: group %d", group)
	}
}
