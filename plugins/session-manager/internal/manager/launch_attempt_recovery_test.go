package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestRestartLaunchAttemptsAreObservedNeverRelaunched(t *testing.T) {
	for _, evidence := range []string{"missing", "alive", "gone", "unreadable"} {
		t.Run(evidence, func(t *testing.T) {
			ctx := context.Background()
			manager, state, runtime := nativeManagerFixture(t)
			trapRestartLaunches(t, manager)
			manager.processObserver = processObserverFixture(t)
			r, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: testCommand, InputDigest: testDigest(evidence), Operation: "worker.spawn", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
				t.Fatal(err)
			}
			attempt, err := state.AttemptReservation(ctx, r.CommandID)
			if err != nil {
				t.Fatal(err)
			}
			p, err := state.BeginProbe(ctx, config.CodexAdapterID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := encodeProfileSnapshot(manager.config.Profiles["default"], nativeAccount)
			if err != nil {
				t.Fatal(err)
			}
			binding, _, _, err := state.CreateSpawn(ctx, store.SpawnRequest{CommandID: "cmd_journal_launch", InputDigest: testDigest(evidence + "-journal"), ProfileID: "default", AdapterID: config.CodexAdapterID, AdapterVersion: "1", SubjectNamespace: "codex", ProfileSnapshot: snapshot})
			if err != nil {
				t.Fatal(err)
			}
			worker, workerOwner, err := state.BeginWorkerLaunch(ctx, binding.ID, binding.OriginCommandID, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if evidence != "missing" {
				identity, err := manager.processObserver.Capture(301)
				if err != nil {
					t.Fatal(err)
				}
				if err := state.RecordReservationProcess(ctx, r.CommandID, attempt, identity); err != nil {
					t.Fatal(err)
				}
				if err := state.RecordProbeProcess(ctx, p.ID, identity); err != nil {
					t.Fatal(err)
				}
				if err := state.RecordWorkerLaunchProcess(ctx, worker.ID, workerOwner, identity); err != nil {
					t.Fatal(err)
				}
				if evidence == "gone" {
					if err := os.Remove(filepath.Join(manager.processObserver.ProcRoot, "301", "stat")); err != nil {
						t.Fatal(err)
					}
					manager.processObserver.GroupExists = func(int) (bool, error) { return false, nil }
				} else if evidence == "unreadable" {
					if err := os.WriteFile(filepath.Join(manager.processObserver.ProcRoot, "301", "stat"), []byte("malformed"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for range 2 {
				if err := manager.ReconcileRestart(ctx); err != nil {
					t.Fatal(err)
				}
				got, found, err := state.BindingReservation(ctx, r.CommandID)
				want := "launch_unresolved"
				if evidence == "gone" {
					want = "failed"
				}
				if err != nil || !found || got.State != want || !got.ReportPending {
					t.Fatalf("recovered=%+v found=%v err=%v", got, found, err)
				}
				probe, err := state.ProbeAttempt(ctx, p.ID)
				wantProbe := "unresolved"
				if evidence == "gone" {
					wantProbe = "closed"
				}
				if err != nil || probe.State != wantProbe {
					t.Fatalf("recovered probe=%+v err=%v", probe, err)
				}
				if runtime.launched != 0 {
					t.Fatalf("restart relaunched %d controllers", runtime.launched)
				}
				pending, err := state.ListWorkerLaunchAttempts(ctx)
				if err != nil || (evidence == "gone" && len(pending) != 0) || (evidence != "gone" && (len(pending) != 1 || pending[0].State != "unresolved")) {
					t.Fatalf("journal launch recovery=%+v %v", pending, err)
				}
				if evidence != "gone" {
					if _, _, err := state.BeginWorkerLaunch(ctx, binding.ID, binding.OriginCommandID, "inspection"); err == nil {
						t.Fatal("restart allowed another launch over an unresolved creator")
					}
				}
			}
		})
	}
}

func TestRestartFailsPreAttemptReservationsAndReleasesLocator(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprint(registered), func(t *testing.T) {
			ctx := context.Background()
			manager, state, _ := nativeManagerFixture(t)
			trapRestartLaunches(t, manager)
			request := store.BindingReservationRequest{CommandID: testCommand, InputDigest: testDigest("pre-attempt"), Operation: "worker.enroll", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex", NativeLocator: "exact-thread"}
			r, _, err := state.ReserveBinding(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			member := "mem_00000000000000000000000000"
			if registered {
				if err := state.RegisterReservation(ctx, r.CommandID, member, 4); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := manager.ReconcileRestart(ctx); err != nil {
					t.Fatal(err)
				}
				got, found, err := state.BindingReservation(ctx, r.CommandID)
				if err != nil || !found || got.State != "failed" || got.TerminalCode != "manager_restarted" || !got.ReportPending || got.AttemptStartedAt != nil {
					t.Fatalf("restarted=%+v found=%v err=%v", got, found, err)
				}
				if registered && (got.RegisteredMemberID != member || got.RegisteredMemberEpoch != 4) {
					t.Fatalf("registration link lost: %+v", got)
				}
			}
			request.CommandID = "cmd_next_enroll"
			request.InputDigest = testDigest("next")
			if _, _, err := state.ReserveBinding(ctx, request); err != nil {
				t.Fatalf("locator orphaned: %v", err)
			}
		})
	}
}

type noRestartLaunch struct {
	CodexRuntime
	t *testing.T
}

func (r noRestartLaunch) Launch(context.Context, RegisteredBinding, config.Profile) (CodexController, error) {
	r.t.Fatal("restart attempted to launch a native controller")
	return nil, fmt.Errorf("forbidden restart launch")
}

func trapRestartLaunches(t *testing.T, manager *NativeManager) {
	t.Helper()
	manager.runtime = noRestartLaunch{CodexRuntime: manager.runtime, t: t}
	manager.claudeRuntime = noRestartClaudeLaunch{ClaudeRuntime: manager.claudeRuntime, t: t}
	manager.copilotRuntime = noRestartCopilotLaunch{CopilotRuntime: manager.copilotRuntime, t: t}
	manager.openCodeRuntime = noRestartOpenCodeLaunch{OpenCodeRuntime: manager.openCodeRuntime, t: t}
	manager.cursorRuntime = noRestartCursorLaunch{CursorRuntime: manager.cursorRuntime, t: t}
	manager.candidateRuntimes["fixture-candidate"] = noRestartCandidateLaunch{CandidateACPRuntime: &fakeCandidateACPRuntime{}, t: t}
}

type noRestartClaudeLaunch struct {
	ClaudeRuntime
	t *testing.T
}

func (r noRestartClaudeLaunch) LaunchNew(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error) {
	r.t.Fatal("restart called Claude LaunchNew")
	return nil, fmt.Errorf("forbidden launch")
}
func (r noRestartClaudeLaunch) LaunchResume(context.Context, RegisteredBinding, config.Profile, string, string) (ClaudeController, error) {
	r.t.Fatal("restart called Claude LaunchResume")
	return nil, fmt.Errorf("forbidden launch")
}

type noRestartCopilotLaunch struct {
	CopilotRuntime
	t *testing.T
}

func (r noRestartCopilotLaunch) Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error) {
	r.t.Fatal("restart called Copilot Launch")
	return nil, fmt.Errorf("forbidden launch")
}

type noRestartOpenCodeLaunch struct {
	OpenCodeRuntime
	t *testing.T
}

func (r noRestartOpenCodeLaunch) Launch(context.Context, RegisteredBinding, config.Profile) (OpenCodeController, error) {
	r.t.Fatal("restart called OpenCode Launch")
	return nil, fmt.Errorf("forbidden launch")
}

type noRestartCursorLaunch struct {
	CursorRuntime
	t *testing.T
}

func (r noRestartCursorLaunch) Launch(context.Context, RegisteredBinding, config.Profile) (CursorController, error) {
	r.t.Fatal("restart called Cursor Launch")
	return nil, fmt.Errorf("forbidden launch")
}

type noRestartCandidateLaunch struct {
	CandidateACPRuntime
	t *testing.T
}

func (r noRestartCandidateLaunch) Launch(context.Context, RegisteredBinding, config.Profile) (CopilotController, error) {
	r.t.Fatal("restart called candidate ACP Launch")
	return nil, fmt.Errorf("forbidden launch")
}

func TestRepeatedRestartCannotRecoverNewLiveWork(t *testing.T) {
	ctx := context.Background()
	manager, state, _ := nativeManagerFixture(t)
	trapRestartLaunches(t, manager)
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	r, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: testCommand, InputDigest: testDigest("live-after-start"), Operation: "worker.spawn", ProfileID: "default", AdapterID: config.CodexAdapterID, SubjectNamespace: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.RegisterReservation(ctx, r.CommandID, "", 0); err != nil {
		t.Fatal(err)
	}
	owner, err := state.AttemptReservation(ctx, r.CommandID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := state.BeginProbe(ctx, config.CodexAdapterID)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.ReconcileRestart(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := state.ProbeAttempt(ctx, p.ID); err != nil || got.State != "attempted" {
		t.Fatalf("live probe fenced: %+v err=%v", got, err)
	}
	if got, found, err := state.BindingReservation(ctx, r.CommandID); err != nil || !found || got.State != "launch_attempted" {
		t.Fatalf("live reservation fenced: %+v err=%v", got, err)
	}
	if err := state.RecordReservationProcess(ctx, r.CommandID, owner, storeProcessIdentity()); err != nil {
		t.Fatalf("live winner lost capability: %v", err)
	}
}

func storeProcessIdentity() nativeprocess.Identity {
	return nativeprocess.Identity{PID: 301, GroupID: 301, StartTicks: 42, BootID: "fixture-boot"}
}
