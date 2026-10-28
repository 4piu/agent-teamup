package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// fakeHolds is an in-memory core: open, released (tombstoned) and an event log.
type fakeHolds struct {
	mu       sync.Mutex
	open     map[string]bool
	released map[string]bool
	events   []string
	failOpen error
	// onOpen runs inside OpenWorkHold, to model work racing the hold PUT.
	onOpen func(string)
	// failList models a server drain, which refuses hold listing.
	failList error
	// failRelease fails the next release calls while it is non-zero.
	failRelease int
}

func newFakeHolds() *fakeHolds {
	return &fakeHolds{open: map[string]bool{}, released: map[string]bool{}}
}

func (f *fakeHolds) OpenWorkHold(_ context.Context, id string) (teamup.WorkHold, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "open "+id)
	if f.onOpen != nil {
		f.onOpen(id)
	}
	if f.failOpen != nil {
		return teamup.WorkHold{}, false, f.failOpen
	}
	if f.released[id] {
		return teamup.WorkHold{}, false, teamup.ErrHoldReleased
	}
	created := !f.open[id]
	f.open[id] = true
	return teamup.WorkHold{HoldID: id}, created, nil
}

func (f *fakeHolds) ReleaseWorkHold(_ context.Context, id string) (teamup.WorkHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "release "+id)
	if f.failRelease > 0 {
		f.failRelease--
		return teamup.WorkHold{}, errors.New("release response lost")
	}
	delete(f.open, id)
	f.released[id] = true
	now := time.Now()
	return teamup.WorkHold{HoldID: id, ReleasedAt: &now}, nil
}

func (f *fakeHolds) ListOpenWorkHolds(context.Context) ([]teamup.WorkHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failList != nil {
		return nil, f.failList
	}
	ids := make([]string, 0, len(f.open))
	for id := range f.open {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	holds := make([]teamup.WorkHold, 0, len(ids))
	for _, id := range ids {
		holds = append(holds, teamup.WorkHold{HoldID: id})
	}
	return holds, nil
}

func (f *fakeHolds) isOpen(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open[id]
}

func holdsTestManager(t *testing.T) (*NativeManager, *store.Store, *fakeHolds) {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := openFixtureStore(authorizedContext(), filepath.Join(directory, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	holds := newFakeHolds()
	return &NativeManager{store: state, holds: &workHolds{client: holds}, launchLifetime: &launchLifetime{}}, state, holds
}

func holdsSpawn(command string) store.SpawnRequest {
	sum := sha256.Sum256([]byte(command))
	return store.SpawnRequest{CommandID: command, InputDigest: hex.EncodeToString(sum[:]), ProfileID: "default",
		AdapterID: "codex-app-server", AdapterVersion: "0.153.4", SubjectNamespace: "codex",
		ProfileSnapshot: json.RawMessage(`{"model":"luna","reasoning_effort":"low","sandbox":"danger-full-access"}`)}
}

func TestAcquisitionHoldIDMatchesSharedFixture(t *testing.T) {
	if got := acquisitionHoldID("cmd_process_acquire/7"); got != "acq:4c7ffd43e53058fe6b6ddd56f1da8cdec0098eb51f25c84f430a1d9dc6f405e1" {
		t.Fatalf("acquisition hold id = %s", got)
	}
}

// A launch whose hold cannot be opened never starts: the attempt closes with
// never-started proof and the error is returned.
func TestLaunchRefusedWithoutHold(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	binding, _, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_hold_refused"))
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []error{errors.New("core unavailable"), teamup.ErrHoldReleased} {
		holds.failOpen = failure
		acquisition := &nativeAcquisition{manager: manager, bindingID: binding.ID, commandID: binding.OriginCommandID,
			authority: manager.launchAuthority(binding.ID, "codex-app-server")}
		err := acquisition.beforeLaunch(ctx, false)
		if !errors.Is(err, failure) {
			t.Fatalf("beforeLaunch = %v, want %v", err, failure)
		}
		attempt, found, readErr := state.WorkerLaunchAttempt(ctx, acquisition.launchAttempt.ID)
		if readErr != nil || !found || attempt.State != "closed" {
			t.Fatalf("refused attempt = %+v found=%v err=%v", attempt, found, readErr)
		}
	}
}

// The successor acquisition's hold is opened before the store commit that
// first refers to it.
func TestTransferOpensAcquisitionHoldFirst(t *testing.T) {
	manager, _, holds := holdsTestManager(t)
	committed := false
	err := manager.transferToAcquisition(authorizedContext(), "cmd_x/1", func() error {
		if !holds.isOpen(acquisitionHoldID("cmd_x/1")) {
			t.Fatal("the store commit ran before the acquisition hold was open")
		}
		committed = true
		return nil
	})
	if err != nil || !committed {
		t.Fatalf("transfer err=%v committed=%v", err, committed)
	}
	holds.failOpen = errors.New("core unavailable")
	err = manager.transferToAcquisition(authorizedContext(), "cmd_y/1", func() error {
		t.Fatal("a transfer committed without its acquisition hold")
		return nil
	})
	if err == nil {
		t.Fatal("a failed acquisition hold did not refuse the transfer")
	}
}

// The sweep releases only proven-settled episodes and unreferenced
// acquisitions, and keeps unsettled and unrecognized holds.
func TestSweepReleasesOnlyProvenSettlement(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_sweep"))
	if err != nil {
		t.Fatal(err)
	}
	open, owner, err := state.BeginWorkerLaunch(ctx, binding.ID, binding.OriginCommandID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	other, _, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_sweep_closed"))
	if err != nil {
		t.Fatal(err)
	}
	closed, closedOwner, err := state.BeginWorkerLaunch(ctx, other.ID, other.OriginCommandID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.FinishWorkerLaunchNotStarted(ctx, closed.ID, closedOwner, notStartedBecause(errors.New("no start"))); err != nil {
		t.Fatal(err)
	}
	probe, err := state.BeginProbe(ctx, "codex-app-server")
	if err != nil {
		t.Fatal(err)
	}
	referenced := acquisitionHoldID(store.AcquisitionID(journal)) // active journal
	finished, finishedJournal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_sweep_finished"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Complete(ctx, finishedJournal.CommandID, "failed", store.Patch{}); err != nil {
		t.Fatal(err)
	}
	_ = finished
	unknown := acquisitionHoldID("cmd_gone/3") // no local journal produced it
	keep := []string{launchHoldID(open.ID), probeHoldID(probe.ID), referenced, unknown, "launch:wla_unknown", "res:cmd_unknown", "other:thing"}
	release := []string{launchHoldID(closed.ID), acquisitionHoldID(store.AcquisitionID(finishedJournal))}
	for _, id := range append(append([]string(nil), keep...), release...) {
		holds.open[id] = true
	}
	if err := manager.sweepWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range keep {
		if !holds.isOpen(id) {
			t.Errorf("unsettled or unrecognized hold %s was released", id)
		}
	}
	for _, id := range release {
		if holds.isOpen(id) {
			t.Errorf("settled hold %s was kept", id)
		}
	}
	_ = owner
}

// A sweep waits for an in-flight transfer, so it can never release an
// acquisition hold between its PUT and the commit that refers to it.
func TestSweepWaitsForInflightTransfer(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	entered, release := make(chan struct{}), make(chan struct{})
	transferDone := make(chan error, 1)
	go func() {
		transferDone <- manager.transferToAcquisition(ctx, "cmd_race/1", func() error {
			close(entered)
			<-release
			_, _, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_race")) // its journal now refers to cmd_race/1
			return err
		})
	}()
	<-entered
	sweepDone := make(chan error, 1)
	go func() { sweepDone <- manager.sweepWorkHolds(ctx) }()
	select {
	case err := <-sweepDone:
		t.Fatalf("the sweep ran during an in-flight transfer: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-transferDone; err != nil {
		t.Fatal(err)
	}
	if err := <-sweepDone; err != nil {
		t.Fatal(err)
	}
	if !holds.isOpen(acquisitionHoldID("cmd_race/1")) {
		t.Fatal("the sweep released a just-committed acquisition hold")
	}
}

// Startup re-opens the hold of every unsettled episode before any effect.
func TestRestoreReopensUnsettledEpisodes(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_restore"))
	if err != nil {
		t.Fatal(err)
	}
	attempt, _, err := state.BeginWorkerLaunch(ctx, binding.ID, binding.OriginCommandID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := state.BeginProbe(ctx, "codex-app-server")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.restoreWorkHolds(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{launchHoldID(attempt.ID), probeHoldID(probe.ID), acquisitionHoldID(store.AcquisitionID(journal))} {
		if !holds.isOpen(id) {
			t.Errorf("restore did not reopen %s", id)
		}
	}
}

// A probe whose hold cannot be opened never starts.
func TestProbeRefusedWithoutHold(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	holds.failOpen = errors.New("core unavailable")
	launched := false
	_, finish, err := launchCatalogProbe(authorizedContext(), manager, config.Profile{Adapter: config.CodexAdapterID}, func(context.Context, config.Profile) (CodexCatalogProbe, error) {
		launched = true
		return nil, nil
	})
	finish()
	if err == nil || launched {
		t.Fatalf("probe launched without a hold: err=%v launched=%v", err, launched)
	}
	unsettled, listErr := state.ListUnsettledProbes(authorizedContext())
	if listErr != nil || len(unsettled) != 0 {
		t.Fatalf("refused probe left unsettled: %+v %v", unsettled, listErr)
	}
}

// The production client wires in through SetControlOwnerClient's assertion.
var _ WorkHoldClient = (*teamup.Client)(nil)

// Recovery never runs without the hold of a still-referenced acquisition: a
// released hold is not authority, so restore fails.
func TestRestoreFailsOnReleasedReferencedAcquisition(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	_, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_tombstoned"))
	if err != nil {
		t.Fatal(err)
	}
	holds.released[acquisitionHoldID(store.AcquisitionID(journal))] = true
	if err := manager.restoreWorkHolds(ctx); !errors.Is(err, teamup.ErrHoldReleased) {
		t.Fatalf("restore with a released referenced acquisition = %v", err)
	}
}

// An unknown acquisition stays held on an empty store.
func TestSweepKeepsUnknownAcquisitionOnEmptyStore(t *testing.T) {
	manager, _, holds := holdsTestManager(t)
	unknown := acquisitionHoldID("cmd_never_here/1")
	holds.open[unknown] = true
	if err := manager.sweepWorkHolds(authorizedContext()); err != nil {
		t.Fatal(err)
	}
	if !holds.isOpen(unknown) {
		t.Fatal("an acquisition with no local source was released")
	}
}

// The same holds for a live native process and a managed owner, after the
// journal itself has finished.
func TestRestoreFailsOnReleasedLiveProcessOrOwner(t *testing.T) {
	for _, reference := range []string{"process", "owner"} {
		t.Run(reference, func(t *testing.T) {
			manager, state, holds := holdsTestManager(t)
			ctx := authorizedContext()
			binding, journal, _, err := state.CreateSpawn(ctx, holdsSpawn("cmd_ref_"+reference))
			if err != nil {
				t.Fatal(err)
			}
			acquisition := store.AcquisitionID(journal)
			switch reference {
			case "process":
				identity := nativeprocess.Identity{PID: 4242, GroupID: 4242, StartTicks: 912345, BootID: "fixture-boot-identity"}
				if err := state.RecordNativeProcess(ctx, binding.ID, journal.CommandID, identity); err != nil {
					t.Fatal(err)
				}
			case "owner":
				claim := store.ControlClaim{EffectEpoch: 1, CommandID: journal.CommandID, SubjectNamespace: binding.SubjectNamespace, SubjectValue: binding.NativeLocator, DisplayName: "Worker",
					BindingID: binding.ID, AcquisitionID: acquisition, ExpectedRevision: binding.Revision}
				if _, err := state.PrepareControlClaim(ctx, claim); err != nil {
					t.Fatal(err)
				}
				owner := store.ControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: binding.ID, AcquisitionID: acquisition, Revision: binding.Revision + 1}
				if _, err := state.RecordControlOwner(ctx, binding.ID, acquisition, "mem_00000000000000000000000004", owner); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := state.Complete(ctx, journal.CommandID, "failed", store.Patch{}); err != nil {
				t.Fatal(err)
			}
			referenced, err := state.ReferencedAcquisitionIDs(ctx)
			if err != nil || !referenced[acquisition] {
				t.Fatalf("the %s does not reference its acquisition: %v %v", reference, referenced, err)
			}
			holds.released[acquisitionHoldID(acquisition)] = true
			if err := manager.restoreWorkHolds(ctx); !errors.Is(err, teamup.ErrHoldReleased) {
				t.Fatalf("restore with a released %s acquisition = %v", reference, err)
			}
		})
	}
}

type acceptRegistration struct{ calls int }

func (c *acceptRegistration) RegisterBinding(context.Context, teamup.BindingRegistration) (teamup.BindingRegistrationResult, error) {
	c.calls++
	return teamup.BindingRegistrationResult{}, nil
}

// A reservation whose hold cannot be opened records no attempt: it stays
// registered, outside the unsettled inventory, and the error is returned.
func TestReservationRefusedWithoutHold(t *testing.T) {
	manager, state, holds := holdsTestManager(t)
	ctx := authorizedContext()
	registration := &acceptRegistration{}
	manager.SetBindingRegistrationClient(registration)
	for index, failure := range []error{errors.New("core unavailable"), teamup.ErrHoldReleased} {
		command := []string{"cmd_res_refused_a", "cmd_res_refused_b"}[index]
		holds.failOpen = failure
		acquisition := &nativeAcquisition{manager: manager, commandID: command}
		err := acquisition.beginReservation(ctx, store.BindingReservationRequest{CommandID: command, InputDigest: testDigest(command),
			Operation: "worker.spawn", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex"})
		if !errors.Is(err, failure) {
			t.Fatalf("beginReservation = %v, want %v", err, failure)
		}
		reservation, found, readErr := state.BindingReservation(ctx, command)
		if readErr != nil || !found || reservation.State != "registered" || reservation.AttemptStartedAt != nil {
			t.Fatalf("refused reservation = %+v found=%v err=%v", reservation, found, readErr)
		}
	}
	if registration.calls != 4 {
		t.Fatalf("registration calls = %d, want new and confirm for each", registration.calls)
	}
	unsettled, err := state.ListUnsettledReservations(ctx)
	if err != nil || len(unsettled) != 0 {
		t.Fatalf("refused reservations entered the unsettled inventory: %+v %v", unsettled, err)
	}
}
