package resources

import (
	"context"
	"errors"
	"math"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/process"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

// Diagnostics take a fresh one-second CPU sample, shared only by concurrent readers.
const sampleLength = time.Second

var (
	errChangedIdentity     = errors.New("process identity changed")
	errOwnedByAnotherGroup = errors.New("process belongs to another group")
)

// ProcessTableError means process enumeration failed for the whole sample.
type ProcessTableError struct{ cause error }

func (e *ProcessTableError) Error() string { return e.cause.Error() }
func (e *ProcessTableError) Unwrap() error { return e.cause }

type Target struct {
	Kind     string
	PluginID string
	MemberID string
	Process  localruntime.ProcessIdentity
}

type Group struct {
	Kind        string   `json:"kind"`
	PluginID    string   `json:"plugin_id,omitempty"`
	MemberID    string   `json:"member_id,omitempty"`
	State       string   `json:"state"`
	Reason      string   `json:"reason,omitempty"`
	CPUPercent  *float64 `json:"cpu_percent,omitempty"`
	MemoryBytes *uint64  `json:"memory_bytes,omitempty"`
	Processes   *int     `json:"processes,omitempty"`
}

type Diagnostics struct {
	MeasuredAt time.Time `json:"measured_at"`
	SampleMS   int64     `json:"sample_ms"`
	Groups     []Group   `json:"groups"`
}

type flight struct {
	done        chan struct{}
	diagnostics Diagnostics
	err         error
}

type Sampler struct {
	mu     sync.Mutex
	active *flight
}

func (s *Sampler) Read(ctx context.Context, targets func(context.Context) ([]Target, error)) (Diagnostics, error) {
	s.mu.Lock()
	current := s.active
	if current == nil {
		current = &flight{done: make(chan struct{})}
		s.active = current
		go func() {
			sampleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			roots, err := targets(sampleCtx)
			if err == nil {
				current.diagnostics, err = measure(sampleCtx, roots, systemTable, sampleLength)
			}
			current.err = err
			s.mu.Lock()
			s.active = nil
			close(current.done)
			s.mu.Unlock()
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return Diagnostics{}, ctx.Err()
	case <-current.done:
		return current.diagnostics, current.err
	}
}

type entry struct {
	parent      int
	identity    localruntime.ProcessIdentity
	identityErr error
	identify    func() (localruntime.ProcessIdentity, error)
	times       func(context.Context) (float64, error)
	memory      func(context.Context) (uint64, error)
}

func systemTable(ctx context.Context) (map[int]entry, error) {
	pids, err := process.PidsWithContext(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[int]entry, len(pids))
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &process.Process{Pid: pid}
		identity, parent, err := localruntime.ProcessAncestry(int(pid))
		result[int(pid)] = entry{
			parent:      parent,
			identity:    identity,
			identityErr: err,
			identify:    func() (localruntime.ProcessIdentity, error) { return localruntime.IdentifyProcess(int(pid)) },
			times: func(ctx context.Context) (float64, error) {
				times, err := p.TimesWithContext(ctx)
				if err != nil {
					return 0, err
				}
				return times.User + times.System, nil
			},
			memory: func(ctx context.Context) (uint64, error) {
				memory, err := p.MemoryInfoWithContext(ctx)
				if err != nil {
					return 0, err
				}
				return memory.RSS, nil
			},
		}
	}
	return result, nil
}

type observation struct {
	identity localruntime.ProcessIdentity
	cpu      float64
}

func (e entry) observe(ctx context.Context) (observation, error) {
	if e.identityErr != nil {
		return observation{}, e.identityErr
	}
	identity, err := e.identify()
	if err != nil {
		return observation{}, err
	}
	if identity != e.identity {
		return observation{}, errChangedIdentity
	}
	seconds, err := e.times(ctx)
	if err != nil {
		return observation{}, err
	}
	current, err := e.identify()
	if err != nil {
		return observation{}, err
	}
	if identity != current {
		return observation{}, errChangedIdentity
	}
	return observation{identity: identity, cpu: seconds}, nil
}

func measure(ctx context.Context, targets []Target, table func(context.Context) (map[int]entry, error), length time.Duration) (Diagnostics, error) {
	first, err := table(ctx)
	if err != nil {
		return Diagnostics{}, &ProcessTableError{cause: err}
	}
	began := time.Now()
	result := Diagnostics{SampleMS: length.Milliseconds(), Groups: make([]Group, len(targets))}
	roots := make(map[int]int)
	starts := make(map[int]observation)
	for i, target := range targets {
		group := Group{Kind: target.Kind, PluginID: target.PluginID, MemberID: target.MemberID, State: "not_running"}
		result.Groups[i] = group
		pid := target.Process.PID
		e, exists := first[pid]
		if pid <= 0 || !exists {
			continue
		}
		err := e.identityErr
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errChangedIdentity) ||
			(err == nil && target.Kind != "room" && e.identity != target.Process) {
			continue
		}
		if err != nil {
			unavailable(&result.Groups[i], err)
			continue
		}
		if other, exists := roots[pid]; exists {
			if targets[other].Kind == "room" || target.Kind != "worker" || targets[other].Kind == "worker" {
				unavailable(&result.Groups[i], errOwnedByAnotherGroup)
				continue
			}
			unavailable(&result.Groups[other], errOwnedByAnotherGroup)
		}
		roots[pid] = i
		start, err := e.observe(ctx)
		if err != nil {
			unavailable(&result.Groups[i], err)
			continue
		}
		starts[pid] = start
		result.Groups[i].State = "measured"
	}
	for pid, e := range first {
		if _, isRoot := roots[pid]; isRoot || groupFor(pid, first, roots, targets) < 0 {
			continue
		}
		if start, err := e.observe(ctx); err == nil {
			starts[pid] = start
		}
	}
	timer := time.NewTimer(length)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return Diagnostics{}, ctx.Err()
	case <-timer.C:
	}
	last, err := table(ctx)
	if err != nil {
		return Diagnostics{}, &ProcessTableError{cause: err}
	}
	measuredAt := time.Now()
	endRoots := make(map[int]int, len(roots))
	for pid, i := range roots {
		group := &result.Groups[i]
		e, exists := last[pid]
		if !exists {
			unavailable(group, os.ErrNotExist)
			continue
		}
		if e.identityErr == nil && e.identity != first[pid].identity {
			group.State, group.Reason = "not_running", ""
			continue
		}
		// A root whose ownership was verified still reserves its tree if a
		// counter is unavailable. A replacement PID does not reserve it.
		endRoots[pid] = i
		if group.State != "measured" {
			continue
		}
		end, rss, err := ending(ctx, e)
		if errors.Is(err, errChangedIdentity) || (err == nil && end.identity != starts[pid].identity) {
			result.Groups[i].State = "not_running"
			continue
		}
		if err != nil {
			unavailable(&result.Groups[i], err)
			continue
		}
		seconds := cpuDelta(starts[pid], end)
		count := 1
		result.Groups[i].CPUPercent = &seconds
		result.Groups[i].MemoryBytes = &rss
		result.Groups[i].Processes = &count
	}
	for pid, e := range last {
		if _, isRoot := endRoots[pid]; isRoot {
			continue
		}
		i := groupFor(pid, last, endRoots, targets)
		if i < 0 || result.Groups[i].State != "measured" {
			continue
		}
		end, rss, err := ending(ctx, e)
		if err != nil {
			continue
		}
		group := &result.Groups[i]
		if start, ok := starts[pid]; ok && groupFor(pid, first, roots, targets) == i {
			*group.CPUPercent += cpuDelta(start, end)
		}
		*group.MemoryBytes += rss
		(*group.Processes)++
	}
	logical, err := cpu.CountsWithContext(ctx, true)
	if err != nil || logical < 1 {
		logical = runtime.NumCPU()
	}
	wall := measuredAt.Sub(began)
	for i := range result.Groups {
		if seconds := result.Groups[i].CPUPercent; seconds != nil {
			*seconds = cpuPercent(*seconds, wall, logical)
		}
	}
	result.MeasuredAt = measuredAt.UTC()
	return result, nil
}

func groupFor(pid int, table map[int]entry, roots map[int]int, targets []Target) int {
	plugin := -1
	// A table collected while processes fork or exit can contain inconsistent
	// parent links. A self-parent or a chain longer than the table cannot own a process.
	for steps := 0; pid > 0 && steps < len(table); steps++ {
		if i, ok := roots[pid]; ok {
			switch targets[i].Kind {
			case "worker":
				return i
			case "plugin":
				if plugin < 0 {
					plugin = i
				}
			}
		}
		e := table[pid]
		parent := e.parent
		ancestor, exists := table[parent]
		if parent == pid || !exists || ancestor.identityErr != nil || ancestor.identity.Started > e.identity.Started {
			break
		}
		pid = parent
	}
	return plugin
}

func ending(ctx context.Context, e entry) (observation, uint64, error) {
	end, err := e.observe(ctx)
	if err != nil {
		return observation{}, 0, err
	}
	rss, err := e.memory(ctx)
	if err != nil {
		return observation{}, 0, err
	}
	current, err := e.identify()
	if err != nil {
		return observation{}, 0, err
	}
	if current != end.identity {
		return observation{}, 0, errChangedIdentity
	}
	return end, rss, nil
}

func unavailable(group *Group, err error) {
	group.State = "unavailable"
	switch {
	case errors.Is(err, os.ErrNotExist):
		group.Reason = "process ended"
	case errors.Is(err, os.ErrPermission):
		group.Reason = "permission denied"
	case errors.Is(err, errOwnedByAnotherGroup):
		group.Reason = err.Error()
	default:
		group.Reason = "process information could not be read"
	}
}

func cpuDelta(first, last observation) float64 {
	if first.identity != last.identity || last.cpu < first.cpu {
		return 0
	}
	return last.cpu - first.cpu
}

func cpuPercent(seconds float64, wall time.Duration, logical int) float64 {
	capacity := wall.Seconds() * float64(logical)
	return math.Round(math.Min(seconds*100/capacity, 100)*10) / 10
}
