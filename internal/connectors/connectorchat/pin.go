package connectorchat

import (
	"context"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/internal/identity"
)

type pinContextKey struct{}
type childPin struct {
	owner      *PinOwner
	generation uint64
	initial    *PinnedMember
}

// WithPinOwner binds a child to a snapshot and generation of its host owner.
// Replacement children share the owner, never a room's revocable credentials.
func WithPinOwner(ctx context.Context, owner *PinOwner) context.Context {
	if owner == nil {
		return ctx
	}
	generation, pin := owner.NextChild()
	return context.WithValue(ctx, pinContextKey{}, childPin{owner: owner, generation: generation, initial: pin})
}

func PinnedMemberFromContext(ctx context.Context) *PinnedMember {
	if ctx == nil {
		return nil
	}
	child, _ := ctx.Value(pinContextKey{}).(childPin)
	return copyPin(child.initial)
}

// RefreshPinContext starts a new room child using the current host pin. A
// long-lived connector must not reuse the snapshot from its own creation.
func RefreshPinContext(ctx context.Context) context.Context {
	child, ok := ctx.Value(pinContextKey{}).(childPin)
	if !ok {
		return ctx
	}
	return WithPinOwner(ctx, child.owner)
}

func ObservePinnedAttachment(ctx context.Context, pin PinnedMember) error {
	if ctx == nil {
		return nil
	}
	child, ok := ctx.Value(pinContextKey{}).(childPin)
	if !ok {
		return nil
	}
	_, err := child.owner.Observe(child.generation, &pin, false)
	return err
}

// ApplyJoin is called only with a validated explicit-join response. A fresh
// enrollment may select a new incarnation and fences status from old children.
func (owner *PinOwner) ApplyJoin(pin PinnedMember, replayed bool) (bool, error) {
	if err := pin.Validate(); err != nil {
		return false, err
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.pin == nil && replayed {
		return false, nil
	}
	if owner.pin != nil && owner.pin.MemberID != pin.MemberID && replayed {
		return false, ErrPinConflict
	}
	changed := owner.pin == nil || owner.pin.MemberID != pin.MemberID
	if changed {
		owner.pin = copyPin(&pin)
		owner.generation++
	}
	return changed, nil
}

// PinnedMember names the durable member a connector is bound to. The epoch is
// retained process-locally for the process lifetime and is omitted from the pin file.
type PinnedMember struct {
	MemberID       string `json:"member_id"`
	AuthorityEpoch int64  `json:"-"`
}

func (pin PinnedMember) Validate() error {
	if identity.Validate(pin.MemberID, "mem") != nil {
		return errors.New("invalid pinned Teamup membership")
	}
	return nil
}

// PinOwner stores one subject's pin over child replacements. Different native
// subjects need different owners; a subject switch never overwrites another
// subject's incarnation. Child generation is local lifecycle evidence, not the
// server's authority epoch.
type PinOwner struct {
	mu         sync.Mutex
	pin        *PinnedMember
	generation uint64
}

var ErrPinConflict = errors.New("Teamup returned a different membership incarnation; only a fresh explicit join may replace the pinned membership")

func NewPinOwner(initial *PinnedMember) (*PinOwner, error) {
	owner := &PinOwner{}
	if initial != nil {
		if err := initial.Validate(); err != nil {
			return nil, err
		}
		copy := *initial
		owner.pin = &copy
	}
	return owner, nil
}

// NextChild returns a copy so neither hello serialization nor a child can
// mutate the owner's state. Late frames from earlier children are ignored.
func (owner *PinOwner) NextChild() (uint64, *PinnedMember) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	owner.generation++
	return owner.generation, copyPin(owner.pin)
}

func (owner *PinOwner) Pin() *PinnedMember {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	return copyPin(owner.pin)
}

// Observe accepts a current child's initial attachment or identical pin.
// A different pin requires the exact fresh join result: enrolled and not a
// replay. Empty ready frames never erase a pin. No late frame changes it.
func (owner *PinOwner) Observe(generation uint64, pin *PinnedMember, freshEnrolledJoin bool) (bool, error) {
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if generation == 0 || generation != owner.generation {
		return false, nil
	}
	if pin == nil {
		return false, nil
	}
	if err := pin.Validate(); err != nil {
		return false, err
	}
	if owner.pin != nil && owner.pin.MemberID != pin.MemberID && !freshEnrolledJoin {
		return false, ErrPinConflict
	}
	changed := owner.pin == nil || owner.pin.MemberID != pin.MemberID
	owner.pin = copyPin(pin)
	return changed, nil
}

func copyPin(pin *PinnedMember) *PinnedMember {
	if pin == nil {
		return nil
	}
	copy := *pin
	return &copy
}
