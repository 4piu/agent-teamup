package manager

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

func TestReservationConfirmationKeepsOriginalIncarnationAfterNewReplay(t *testing.T) {
	ctx := context.Background()
	_, state, _ := nativeManagerFixture(t)
	r, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: testCommand, InputDigest: testDigest("confirmation"), Operation: "worker.enroll", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex", NativeLocator: "exact-thread"})
	if err != nil {
		t.Fatal(err)
	}
	// The first new response was lost. Its replay, after M1 was dismissed and
	// M2 joined, still returns M1's original link. Persist that exact snapshot.
	m1 := "mem_00000000000000000000000000"
	if err := state.RegisterReservation(ctx, r.CommandID, m1, 7); err != nil {
		t.Fatal(err)
	}
	r, found, err := state.BindingReservation(ctx, r.CommandID)
	if err != nil || !found {
		t.Fatalf("recorded link: %v", err)
	}
	request, err := reservationConfirmation(r)
	if err != nil || request.MemberID == nil || *request.MemberID != m1 || request.ExpectedMemberEpoch == nil || *request.ExpectedMemberEpoch != 7 || request.ExpectedOrigin != "enroll" || request.AllowLegacyAdoption {
		t.Fatalf("confirmation lost original link: %+v err=%v", request, err)
	}
	// A request with the saved incarnation is refused, never re-resolved to M2.
	client := rejectDismissedRegistration{t: t, member: m1}
	_, err = client.RegisterBinding(ctx, request)
	var failure *teamup.ResponseError
	if !errors.As(err, &failure) || failure.Code != "member_dismissed" {
		t.Fatalf("confirmation=%v", err)
	}
	if got, _, err := state.BindingReservation(ctx, r.CommandID); err != nil || got.State != "registered" || got.AttemptStartedAt != nil {
		t.Fatalf("refusal crossed attempt boundary: %+v err=%v", got, err)
	}
}

// This is a request-construction regression. End-to-end zero-launch evidence
// additionally requires the runtime wiring, which is not part of foundation.
type rejectDismissedRegistration struct {
	t      *testing.T
	member string
}

func (c rejectDismissedRegistration) RegisterBinding(_ context.Context, r teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	if r.MemberID == nil || *r.MemberID != c.member {
		c.t.Fatal("confirmation looked up a replacement")
	}
	return teamup.BindingRegistrationResult{}, &teamup.ResponseError{Status: 409, Code: "member_dismissed", Message: "original incarnation dismissed"}
}

func TestReservationConfirmationRequiresAPersistedModernLink(t *testing.T) {
	for _, r := range []store.BindingReservation{
		{},
		{BindingID: "bnd", State: "reserved", Operation: "worker.spawn"},
		{BindingID: "bnd", State: "registered", Operation: "worker.spawn", RegisteredMemberID: "mem_00000000000000000000000000", RegisteredMemberEpoch: 1},
		{BindingID: "bnd", State: "registered", Operation: "worker.enroll", RegisteredMemberID: "mem_00000000000000000000000000"},
		{BindingID: "bnd", State: "launch_attempted", Operation: "worker.spawn"},
		{BindingID: "bnd", State: "consumed", Operation: "worker.spawn"},
		{BindingID: "bnd", State: "failed", Operation: "worker.spawn"},
		{BindingID: "bnd", State: "launch_unresolved", Operation: "worker.spawn"},
	} {
		if _, err := reservationConfirmation(r); err == nil {
			t.Fatalf("accepted invalid reservation: %+v", r)
		}
	}
	r := store.BindingReservation{BindingID: "bnd", State: "registered", Operation: "worker.spawn"}
	got, err := reservationConfirmation(r)
	if err != nil || got.MemberID != nil || got.ExpectedMemberEpoch != nil || got.ExpectedOrigin != "spawn" || got.AllowLegacyAdoption {
		t.Fatalf("unlinked spawn: %+v err=%v", got, err)
	}
}
