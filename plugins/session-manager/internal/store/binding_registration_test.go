package store

import (
	"context"
	"errors"
	"testing"
)

func TestBindingRegistrationPinsIncarnationAndNeverAssumesLegacy(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b, _, _, err := s.CreateSpawn(ctx, spawn("cmd_registration"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.BindingRegistration(ctx, b.ID)
	if err != nil || r.Origin != "spawn" || r.Registered || r.MemberID != "" {
		t.Fatalf("new: %+v %v", r, err)
	}
	if err = s.RecordBindingRegistration(ctx, b.ID, "legacy", "", 0); !errors.Is(err, ErrIdentity) {
		t.Fatalf("legacy substitution: %v", err)
	}
	if err = s.RecordBindingRegistration(ctx, b.ID, "spawn", reservedMember, 4); !errors.Is(err, ErrIdentity) {
		t.Fatalf("linked new spawn: %v", err)
	}
	if err = s.RecordBindingRegistration(ctx, b.ID, "spawn", "", 0); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordBindingRegistration(ctx, b.ID, "spawn", reservedMember, 4); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordBindingRegistration(ctx, b.ID, "spawn", reservedMember, 4); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		member string
		epoch  int64
	}{{"", 0}, {reservedMember, 5}, {"mem_0123456789abcdefghjkmnpqrt", 4}} {
		if err = s.RecordBindingRegistration(ctx, b.ID, "spawn", tc.member, tc.epoch); !errors.Is(err, ErrIdentity) {
			t.Fatalf("changed incarnation: %v", err)
		}
	}
	r, err = s.BindingRegistration(ctx, b.ID)
	if err != nil || r.MemberID != reservedMember || r.MemberEpoch != 4 || !r.Registered {
		t.Fatalf("recorded: %+v %v", r, err)
	}
}
