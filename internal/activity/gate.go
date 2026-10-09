// Package activity decides when a project server is unused. It admits uses
// and creator reservations, and commits idle drain only after a durable hold
// read taken while admission is closed. The database is the only source of
// durable holds; the gate keeps none in memory.
package activity

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The intent header every client sends on /v1 requests.
const (
	IntentHeader  = "Teamup-Intent"
	IntentUse     = "use"
	IntentPassive = "passive"
)

// ErrDraining is the gate's refusal. It proves the request was never admitted.
var ErrDraining = errors.New("not admitted: server is draining")

// Phase is the deadline rule currently applied.
type Phase string

const (
	PhaseStartupGrace Phase = "startup_grace"
	PhaseActive       Phase = "active"
)

type mode int

const (
	modeOpen mode = iota
	modeClosing
	modeDraining
)

// HoldCounts is one consistent read of the durable holds.
type HoldCounts struct {
	DeliveryInput   int64 `json:"delivery_input"`
	CommandDispatch int64 `json:"command_dispatch"`
	ControlOutbox   int64 `json:"control_outbox"`
	ManagerWork     int64 `json:"manager_work"`
	Fixture         int64 `json:"-"`
}

// Total reports the number of holds of every kind.
func (counts HoldCounts) Total() int64 {
	return counts.DeliveryInput + counts.CommandDispatch + counts.ControlOutbox + counts.ManagerWork + counts.Fixture
}

// Observation is the diagnostic result of the last completed hold read.
type Observation struct {
	ObservedAt time.Time
	Counts     HoldCounts
}

// Config sets the two deadlines and the recheck delay after a held check.
type Config struct {
	StartupGrace time.Duration
	IdleTimeout  time.Duration
	// Recheck bounds how often a held server reads the database again.
	Recheck time.Duration
	Now     func() time.Time
}

// Gate is guarded by one leaf mutex. Nothing holds another lock while taking
// it, and it performs no I/O or callbacks while held.
type Gate struct {
	mu          sync.Mutex
	config      Config
	ready       bool
	manual      bool
	phase       Phase
	readyAt     time.Time
	lastUse     time.Time
	notBefore   time.Time
	inflight    int
	reserved    int
	mode        mode
	generation  uint64
	wake        chan struct{}
	observation *Observation
}

// New returns an open gate in startup grace that is not yet ready.
func New(config Config) *Gate {
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Recheck <= 0 {
		config.Recheck = 15 * time.Second
	}
	return &Gate{config: config, phase: PhaseStartupGrace, wake: make(chan struct{})}
}

// SetReady starts the startup grace. Idle checks are refused before it.
func (gate *Gate) SetReady() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if !gate.ready {
		gate.ready = true
		gate.readyAt = gate.config.Now()
	}
}

// SetManual sets or clears the manual hold. Setting it invalidates a pending
// close and wakes its waiters.
func (gate *Gate) SetManual(held bool) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.manual = held
	if held && gate.mode == modeClosing {
		gate.mode = modeOpen
		gate.invalidateLocked()
	}
}

// BeginDrain is an explicit stop. It ignores holds and is never reopened.
func (gate *Gate) BeginDrain() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.mode != modeDraining {
		gate.mode = modeDraining
		gate.invalidateLocked()
	}
}

// Draining reports whether admission is permanently closed.
func (gate *Gate) Draining() bool {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.mode == modeDraining
}

func (gate *Gate) invalidateLocked() {
	gate.generation++
	close(gate.wake)
	gate.wake = make(chan struct{})
}

// Settle ends one admitted use. Done is safe to call more than once.
type Settle struct {
	gate *Gate
	once sync.Once
}

// Done records the end of the use.
func (settle *Settle) Done() {
	if settle == nil {
		return
	}
	settle.once.Do(func() {
		gate := settle.gate
		gate.mu.Lock()
		defer gate.mu.Unlock()
		gate.inflight--
		gate.lastUse = gate.config.Now()
	})
}

// Reservation covers a creator from before its transaction until its commit
// or rollback is visible. Done is safe to call more than once.
type Reservation struct {
	gate *Gate
	once sync.Once
}

// Done ends the reservation.
func (reservation *Reservation) Done() {
	if reservation == nil {
		return
	}
	reservation.once.Do(func() {
		gate := reservation.gate
		gate.mu.Lock()
		defer gate.mu.Unlock()
		gate.reserved--
	})
}

// AdmitUse admits one use. It waits while a close is being decided, bounded by
// ctx, and returns ErrDraining once drain has begun.
func (gate *Gate) AdmitUse(ctx context.Context) (*Settle, error) {
	if err := gate.admit(ctx, true); err != nil {
		return nil, err
	}
	return &Settle{gate: gate}, nil
}

// Reserve admits one hold creator under the same rules as AdmitUse.
func (gate *Gate) Reserve(ctx context.Context) (*Reservation, error) {
	if err := gate.admit(ctx, false); err != nil {
		return nil, err
	}
	return &Reservation{gate: gate}, nil
}

func (gate *Gate) admit(ctx context.Context, use bool) error {
	for {
		gate.mu.Lock()
		switch gate.mode {
		case modeDraining:
			gate.mu.Unlock()
			return ErrDraining
		case modeClosing:
			wake := gate.wake
			gate.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-wake:
			}
			continue
		}
		// Cancellation wins over admission, including after a wake: a caller
		// that gave up is never counted.
		if err := ctx.Err(); err != nil {
			gate.mu.Unlock()
			return err
		}
		if use {
			gate.inflight++
			gate.lastUse = gate.config.Now()
			gate.phase = PhaseActive
		} else {
			gate.reserved++
		}
		gate.mu.Unlock()
		return nil
	}
}

func (gate *Gate) deadlineLocked() time.Time {
	var deadline time.Time
	if gate.phase == PhaseStartupGrace {
		deadline = gate.readyAt.Add(gate.config.StartupGrace)
	} else {
		deadline = gate.lastUse.Add(gate.config.IdleTimeout)
	}
	if gate.notBefore.After(deadline) {
		return gate.notBefore
	}
	return deadline
}

// Close is one pending idle decision. Exactly one of Decide's outcomes
// applies, and only while its generation is current.
type Close struct {
	gate       *Gate
	generation uint64
}

// TryClose closes admission when the server is ready, unheld, unused past its
// deadline and has no admitted use or open reservation. The caller must read
// the durable holds and then call Decide.
func (gate *Gate) TryClose() (*Close, bool) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if !gate.ready || gate.manual || gate.mode != modeOpen || gate.inflight != 0 || gate.reserved != 0 {
		return nil, false
	}
	if gate.config.Now().Before(gate.deadlineLocked()) {
		return nil, false
	}
	gate.mode = modeClosing
	gate.generation++
	return &Close{gate: gate, generation: gate.generation}, true
}

// Decide commits drain when the read succeeded with no holds, and otherwise
// reopens admission. A stale close is a no-op. It reports whether this call
// began drain.
func (closing *Close) Decide(counts HoldCounts, readErr error) bool {
	gate := closing.gate
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.mode != modeClosing || gate.generation != closing.generation {
		return false
	}
	now := gate.config.Now()
	if readErr == nil {
		gate.observation = &Observation{ObservedAt: now, Counts: counts}
	}
	drain := readErr == nil && counts.Total() == 0 && gate.ready && !gate.manual
	if drain {
		gate.mode = modeDraining
	} else {
		gate.mode = modeOpen
		gate.notBefore = now.Add(gate.config.Recheck)
	}
	gate.invalidateLocked()
	return drain
}

// Snapshot is the gate's diagnostic state.
type Snapshot struct {
	Phase       Phase
	Manual      bool
	Draining    bool
	LastUse     time.Time
	Deadline    time.Time
	Observation *Observation
}

// Snapshot reports the current phase, deadline and last hold observation.
func (gate *Gate) Snapshot() Snapshot {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	snapshot := Snapshot{Phase: gate.phase, Manual: gate.manual, Draining: gate.mode == modeDraining, LastUse: gate.lastUse}
	if gate.ready && !gate.manual {
		snapshot.Deadline = gate.deadlineLocked()
	}
	if gate.observation != nil {
		observation := *gate.observation
		snapshot.Observation = &observation
	}
	return snapshot
}
