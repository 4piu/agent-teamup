package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

var cancelOptions = json.RawMessage(`{}`)

func spawned(t *testing.T, s *Store, command string) (Binding, Journal) {
	t.Helper()
	binding, journal, _, err := s.CreateSpawn(context.Background(), spawn(command))
	if err != nil {
		t.Fatal(err)
	}
	return binding, journal
}

// Every journal captures its binding's epoch when written; a cancel moves the
// epoch, so the spawn is cut off, and its unfinished commands become captured
// creators of the cancel.
func TestCancelCutsOffTheSpawnAndCapturesCreators(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_spawn_cancel")
	if cut, err := s.CommandCutOff(ctx, journal.CommandID); err != nil || cut {
		t.Fatalf("a fresh spawn is cut off: %v %v", cut, err)
	}
	request := ControlRequest{ControlID: "ctl_cancel", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions}
	control, decision, replayed, err := s.AdmitControl(ctx, request)
	if err != nil || decision != "admitted" || replayed || control.Scope != "binding" || control.State != "pending" || control.HoldID != "ctl:ctl_cancel" {
		t.Fatalf("admit = %+v %s %v %v", control, decision, replayed, err)
	}
	if cut, err := s.CommandCutOff(ctx, journal.CommandID); err != nil || !cut {
		t.Fatalf("the cancelled spawn is not cut off: %v %v", cut, err)
	}
	links, err := s.ObligationLinks(ctx, "ctl_cancel", 1)
	if err != nil {
		t.Fatal(err)
	}
	captured := false
	for _, link := range links {
		captured = captured || (link.Kind == ResourceCapturedCreator && link.Identity == journal.CommandID && link.Disposition == "pending")
	}
	if !captured {
		t.Fatalf("spawn not captured: %+v", links)
	}
	// Replay returns the stored decision with no second epoch move; a
	// different request under the same ID conflicts.
	before, _ := s.Get(ctx, binding.ID)
	if _, decision, replayed, err := s.AdmitControl(ctx, request); err != nil || !replayed || decision != "admitted" {
		t.Fatalf("replay = %s %v %v", decision, replayed, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("a replay moved the binding")
	}
	changed := request
	changed.Options = json.RawMessage(`{"other":true}`)
	if _, _, _, err := s.AdmitControl(ctx, changed); !errors.Is(err, ErrCommandConflict) {
		t.Fatalf("conflicting reuse = %v", err)
	}
}

// A spawn already terminal here keeps its result: the cancel is
// not_applicable, final, and moves no epoch.
func TestCancelAfterTerminalSpawnIsNotApplicable(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_spawn_done")
	if _, err := s.db.Exec(`UPDATE journals SET terminal='succeeded',phase='terminal' WHERE command_id=?`, journal.CommandID); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get(ctx, binding.ID)
	control, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_late_cancel", Source: "cancel", BindingID: binding.ID,
		TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "not_applicable" || control.State != "final" {
		t.Fatalf("late cancel = %+v %s %v", control, decision, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("a not_applicable cancel moved the binding")
	}
	if cut, _ := s.CommandCutOff(ctx, journal.CommandID); cut {
		t.Fatal("a not_applicable cancel cut off the spawn")
	}
	if links, _ := s.ObligationLinks(ctx, "ctl_late_cancel", 1); len(links) != 0 {
		t.Fatalf("a not_applicable cancel captured %d links", len(links))
	}
}

// Abandon is operation scope: it cuts off and forces only the target command,
// captures only it, and leaves the binding's epoch alone. An abandon naming a
// command this store never saw still records its cutoff.
func TestAbandonIsOperationScoped(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, target := spawned(t, s, "cmd_abandoned")
	_, other := spawned(t, s, "cmd_unrelated")
	before, _ := s.Get(ctx, binding.ID)
	control, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_abandon", Source: "abandon", TargetCommandID: target.CommandID,
		OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "admitted" || control.Scope != "operation" || control.BindingID != binding.ID {
		t.Fatalf("abandon = %+v %s %v", control, decision, err)
	}
	if after, _ := s.Get(ctx, binding.ID); after.Revision != before.Revision {
		t.Fatal("an abandon moved its binding")
	}
	if cut, _ := s.CommandCutOff(ctx, target.CommandID); !cut {
		t.Fatal("the abandoned command is not cut off")
	}
	if cut, _ := s.CommandCutOff(ctx, other.CommandID); cut {
		t.Fatal("an unrelated command was cut off")
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT request_outcome FROM journals WHERE command_id=?`, target.CommandID).Scan(&outcome); err != nil || outcome != "forced" {
		t.Fatalf("request outcome = %q %v", outcome, err)
	}
	unknown, decision, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_abandon_unknown", Source: "abandon", TargetCommandID: "cmd_never_seen",
		OperationVersion: 1, Options: cancelOptions})
	if err != nil || decision != "admitted" || unknown.BindingID != "" {
		t.Fatalf("abandon of an unseen command = %+v %s %v", unknown, decision, err)
	}
	if links, _ := s.ObligationLinks(ctx, "ctl_abandon_unknown", 1); len(links) != 1 || links[0].Identity != "cmd_never_seen" {
		t.Fatalf("unseen command cutoff links = %+v", links)
	}
}

func TestAdmitControlRefusesMalformedRequests(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	binding, journal := spawned(t, s, "cmd_shape")
	for name, request := range map[string]ControlRequest{
		"cancel without binding": {ControlID: "ctl_a", Source: "cancel", TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions},
		"unknown source":         {ControlID: "ctl_b", Source: "remove", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: cancelOptions},
		"zero version":           {ControlID: "ctl_c", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, Options: cancelOptions},
		"invalid options":        {ControlID: "ctl_d", Source: "cancel", BindingID: binding.ID, TargetCommandID: journal.CommandID, OperationVersion: 1, Options: json.RawMessage(`{`)},
	} {
		if _, _, _, err := s.AdmitControl(ctx, request); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, _, _, err := s.AdmitControl(ctx, ControlRequest{ControlID: "ctl_e", Source: "cancel", BindingID: "bnd_other", TargetCommandID: journal.CommandID,
		OperationVersion: 1, Options: cancelOptions}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel of another binding's spawn = %v", err)
	}
}

// A journal records the core effect epoch its command was dispatched with;
// a command dispatched without one records none.
func TestJournalRecordsCoreAuthority(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	if _, _, _, err := s.CreateSpawn(WithCoreAuthority(ctx, 4), spawn("cmd_with_authority")); err != nil {
		t.Fatal(err)
	}
	if epoch, found, err := s.CoreAuthorityEpoch(ctx, "cmd_with_authority"); err != nil || !found || epoch != 4 {
		t.Fatalf("epoch = %d %v %v", epoch, found, err)
	}
	spawned(t, s, "cmd_without_authority")
	if _, found, err := s.CoreAuthorityEpoch(ctx, "cmd_without_authority"); err != nil || found {
		t.Fatalf("a command without authority recorded one: %v %v", found, err)
	}
}
