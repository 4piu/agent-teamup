package manager

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/service"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const (
	testBinding = "bnd_000102030405060708090a0b0c0d0e0f"
	testCommand = "cmd_0123456789abcdefghjkmnpqrs"
)

type queryStore struct {
	binding store.Binding
	err     error
}

func (source queryStore) Get(context.Context, string) (store.Binding, error) {
	return source.binding, source.err
}
func (source queryStore) GetByOrigin(context.Context, string) (store.Binding, error) {
	return source.binding, source.err
}
func (source queryStore) List(context.Context, string, int) ([]store.Binding, string, error) {
	if source.err != nil {
		return nil, "", source.err
	}
	return []store.Binding{source.binding}, "", nil
}

type mutationRecorder struct {
	spawnOptions     []SpawnOptionsRequest
	spawn            []SpawnRequest
	enroll           []EnrollRequest
	candidates       []EnrollCandidatesRequest
	mutate           []MutationRequest
	configureOptions []ConfigureOptionsRequest
	configure        []ConfigureRequest
	outcome          service.Outcome
	cancel           []CancelRequest
	closeUnresolved  []CloseUnresolvedRequest
	removes          []RemoveRequest
}

type processReaderFixture struct {
	page              processfacts.Page
	err               error
	bindingID, cursor string
	fresh             bool
	limit             int
	summary           processfacts.Summary
	hasSummary        bool
}

func (f *processReaderFixture) Processes(_ context.Context, bindingID string, fresh bool, limit int, cursor string) (processfacts.Page, error) {
	f.bindingID, f.fresh, f.limit, f.cursor = bindingID, fresh, limit, cursor
	return f.page, f.err
}
func (f *processReaderFixture) Summary(store.Binding) (processfacts.Summary, bool) {
	return f.summary, f.hasSummary
}

func TestHandlerProcessWireAndListSummary(t *testing.T) {
	recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: map[string]any{}}}
	reader := &processReaderFixture{page: processfacts.Page{ScanID: "scan"}}
	handler := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: recorder, Processes: reader}
	out := handler.Handle(authorizedContext(), command("worker.processes", false, `{"binding_id":"`+testBinding+`","fresh":true,"limit":17,"cursor":"opaque"}`))
	if out.Terminal != "succeeded" || reader.bindingID != testBinding || !reader.fresh || reader.limit != 17 || reader.cursor != "opaque" {
		t.Fatalf("out=%+v request=%+v", out, reader)
	}
	reader.err = processfacts.ErrInvalidCursor
	if out = handler.Handle(authorizedContext(), command("worker.processes", false, `{"binding_id":"`+testBinding+`","cursor":"bad"}`)); out.Code != "invalid_arguments" {
		t.Fatalf("invalid cursor=%+v", out)
	}
	reader.err = processfacts.ErrScanChanged
	if out = handler.Handle(authorizedContext(), command("worker.processes", false, `{"binding_id":"`+testBinding+`","cursor":"old"}`)); out.Code != "scan_changed" {
		t.Fatalf("scan changed=%+v", out)
	}
	reader.err = ErrProcessSnapshotUnavailable
	if out = handler.Handle(authorizedContext(), command("worker.processes", false, `{"binding_id":"`+testBinding+`"}`)); out.Code != "process_snapshot_unavailable" {
		t.Fatalf("unavailable=%+v", out)
	}
	reader.err = nil
	reader.hasSummary = true
	reader.summary = processfacts.Summary{Processes: 2, ScannedAt: "2026-10-18T00:00:00Z"}
	out = handler.Handle(authorizedContext(), command("worker.list", false, `{}`))
	result, ok := out.Result.(operations.ListResult)
	if !ok || result.Bindings[0].ProcessSummary == nil || result.Bindings[0].ProcessSummary.Processes != 2 {
		t.Fatalf("list summary=%+v", out)
	}
	reader.hasSummary = false
	out = handler.Handle(authorizedContext(), command("worker.list", false, `{}`))
	result = out.Result.(operations.ListResult)
	if result.Bindings[0].ProcessSummary != nil {
		t.Fatalf("unexpected summary=%+v", result)
	}
}

func (recorder *mutationRecorder) SpawnOptions(_ context.Context, request SpawnOptionsRequest) service.Outcome {
	recorder.spawnOptions = append(recorder.spawnOptions, request)
	return recorder.outcome
}

func (recorder *mutationRecorder) Spawn(_ context.Context, request SpawnRequest) service.Outcome {
	recorder.spawn = append(recorder.spawn, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) Enroll(_ context.Context, request EnrollRequest) service.Outcome {
	recorder.enroll = append(recorder.enroll, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) EnrollCandidates(_ context.Context, request EnrollCandidatesRequest) service.Outcome {
	recorder.candidates = append(recorder.candidates, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) Mutate(_ context.Context, request MutationRequest) service.Outcome {
	recorder.mutate = append(recorder.mutate, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) ConfigureOptions(_ context.Context, request ConfigureOptionsRequest) service.Outcome {
	recorder.configureOptions = append(recorder.configureOptions, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) Configure(_ context.Context, request ConfigureRequest) service.Outcome {
	recorder.configure = append(recorder.configure, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) Cancel(_ context.Context, request CancelRequest) service.Outcome {
	recorder.cancel = append(recorder.cancel, request)
	return recorder.outcome
}
func (recorder *mutationRecorder) Remove(_ context.Context, request RemoveRequest) service.Outcome {
	recorder.removes = append(recorder.removes, request)
	return recorder.outcome
}

func (recorder *mutationRecorder) CloseUnresolved(_ context.Context, request CloseUnresolvedRequest) service.Outcome {
	recorder.closeUnresolved = append(recorder.closeUnresolved, request)
	return recorder.outcome
}

func TestHandlerDispatchesStrictTypedOperations(t *testing.T) {
	binding := fixtureBinding()
	for _, test := range []struct {
		operation   string
		destructive bool
		arguments   string
	}{
		{"worker.list", false, `{}`},
		{"worker.inspect", false, `{"binding_id":"` + testBinding + `"}`},
		{"worker.spawn-options", false, `{}`},
		{"worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`},
		{"worker.enroll", true, `{"harness_id":"codex","profile_id":"default","native_conversation_id":"00000000-0000-7000-8000-000000000002"}`},
		{"worker.enroll-candidates", false, `{"harness_id":"opencode","cursor":"page-2"}`},
		{"worker.configure-options", false, `{"binding_id":"` + testBinding + `"}`},
		{"worker.configure", true, `{"binding_id":"` + testBinding + `","expected_revision":7,"model":"terra"}`},
		{"controller.acquire", true, `{"binding_id":"` + testBinding + `","expected_revision":7}`},
		{"controller.release", true, `{"binding_id":"` + testBinding + `","expected_revision":7}`},
	} {
		t.Run(test.operation, func(t *testing.T) {
			recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: binding.Projection()}}
			handler := Handler{Queries: queryStore{binding: binding}, Mutator: recorder}
			outcome := handler.Handle(authorizedContext(), command(test.operation, test.destructive, test.arguments))
			if outcome.Terminal != "succeeded" || outcome.Result == nil {
				t.Fatalf("outcome=%+v", outcome)
			}
			switch test.operation {
			case "worker.spawn":
				if len(recorder.spawn) != 1 || recorder.spawn[0].CommandID != testCommand || len(recorder.spawn[0].InputDigest) != 64 || recorder.spawn[0].Input.ProfileID != "default" {
					t.Fatalf("spawn request=%+v", recorder.spawn)
				}
			case "worker.enroll":
				if len(recorder.enroll) != 1 || recorder.enroll[0].CommandID != testCommand || len(recorder.enroll[0].InputDigest) != 64 || recorder.enroll[0].Input.ProfileID != "default" {
					t.Fatalf("enroll request=%+v", recorder.enroll)
				}
			case "controller.acquire", "controller.release":
				if len(recorder.mutate) != 1 || recorder.mutate[0].Operation != test.operation || recorder.mutate[0].Input.BindingID != testBinding || recorder.mutate[0].Input.ExpectedRevision != 7 {
					t.Fatalf("mutation request=%+v", recorder.mutate)
				}
			case "worker.enroll-candidates":
				if len(recorder.candidates) != 1 || recorder.candidates[0].Input.HarnessID != "opencode" || recorder.candidates[0].Input.Cursor == nil || *recorder.candidates[0].Input.Cursor != "page-2" ||
					len(recorder.spawn) != 0 || len(recorder.enroll) != 0 || len(recorder.mutate) != 0 {
					t.Fatalf("enroll candidates request=%+v", recorder.candidates)
				}
			case "worker.configure-options":
				if len(recorder.configureOptions) != 1 || recorder.configureOptions[0].Input.BindingID != testBinding {
					t.Fatalf("configure options request=%+v", recorder.configureOptions)
				}
			case "worker.configure":
				if len(recorder.configure) != 1 || recorder.configure[0].CommandID != testCommand || recorder.configure[0].Input.Model == nil || *recorder.configure[0].Input.Model != "terra" {
					t.Fatalf("configure request=%+v", recorder.configure)
				}
			default:
				if test.operation == "worker.spawn-options" {
					if len(recorder.spawnOptions) != 1 {
						t.Fatalf("spawn options requests=%+v", recorder.spawnOptions)
					}
					break
				}
				if len(recorder.spawn) != 0 || len(recorder.enroll) != 0 || len(recorder.mutate) != 0 || len(recorder.configureOptions) != 0 || len(recorder.configure) != 0 {
					t.Fatal("query invoked native mutator")
				}
			}
		})
	}
}

// The predecessors of the member-details versions are refused, not served
// through a compatibility path (2026-10-14).
func TestHandlerRefusesPredecessorSpawnAndEnrollVersions(t *testing.T) {
	recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: struct{}{}}}
	handler := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: recorder}
	for operation, old := range map[string]int{"worker.spawn": 2, "worker.enroll": 3} {
		value := command(operation, true, `{"harness_id":"codex"}`)
		value.OperationVersion = old
		if outcome := handler.Handle(authorizedContext(), value); outcome.Code != "unsupported_operation" {
			t.Fatalf("%s version %d = %+v", operation, old, outcome)
		}
	}
}

// worker.enroll-candidates is published as version 1 and read-only; any
// other version or a destructive classification is refused before dispatch.
func TestHandlerGatesEnrollCandidatesVersionAndSafety(t *testing.T) {
	recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: struct{}{}}}
	handler := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: recorder}
	for _, version := range []int{0, 2} {
		value := command("worker.enroll-candidates", false, `{"harness_id":"codex"}`)
		value.OperationVersion = version
		if outcome := handler.Handle(authorizedContext(), value); outcome.Code != "unsupported_operation" {
			t.Fatalf("version %d = %+v", version, outcome)
		}
	}
	if outcome := handler.Handle(authorizedContext(), command("worker.enroll-candidates", true, `{"harness_id":"codex"}`)); outcome.Code != "invalid_command" {
		t.Fatalf("destructive classification = %+v", outcome)
	}
	if outcome := handler.Handle(authorizedContext(), command("worker.enroll-candidates", false, `{"harness_id":"claude"}`)); outcome.Code != "invalid_arguments" {
		t.Fatalf("non-enroll harness = %+v", outcome)
	}
	if len(recorder.candidates) != 0 {
		t.Fatalf("refused commands reached the manager: %+v", recorder.candidates)
	}
}

func TestHandlerRejectsCommandEnvelopeBeforeDispatch(t *testing.T) {
	for name, mutate := range map[string]func(*teamup.Command){
		"caller":      func(command *teamup.Command) { command.RequesterRole = "agent" },
		"command_id":  func(command *teamup.Command) { command.ID = "cmd_not-canonical" },
		"version":     func(command *teamup.Command) { command.OperationVersion = 1 },
		"operation":   func(command *teamup.Command) { command.OperationID = "worker.delete" },
		"destructive": func(command *teamup.Command) { command.Destructive = false },
		"authority for another command": func(command *teamup.Command) {
			command.EffectAuthority = &teamup.EffectAuthority{CommandID: "cmd_other", Epoch: 1}
		},
		"authority without epoch": func(command *teamup.Command) {
			command.EffectAuthority = &teamup.EffectAuthority{CommandID: command.ID}
		},
		"arguments": func(command *teamup.Command) {
			command.Arguments = json.RawMessage(`{"harness_id":"codex","profile_id":"default","extra":true}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: struct{}{}}}
			handler := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: recorder}
			value := command("worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`)
			mutate(&value)
			outcome := handler.Handle(authorizedContext(), value)
			if outcome.Terminal != "failed" || outcome.Code == "" || len(recorder.spawn) != 0 || len(recorder.enroll) != 0 || len(recorder.mutate) != 0 {
				t.Fatalf("outcome=%+v spawn=%+v enroll=%+v mutate=%+v", outcome, recorder.spawn, recorder.enroll, recorder.mutate)
			}
		})
	}
}

func TestHandlerMapsQueryAndMutatorFailures(t *testing.T) {
	recorder := &mutationRecorder{outcome: service.Outcome{Terminal: "outcome_unknown", Code: "native_response_lost", Summary: "native effect could not be established"}}
	handler := Handler{Queries: queryStore{err: store.ErrNotFound}, Mutator: recorder}
	inspect := handler.Handle(authorizedContext(), command("worker.inspect", false, `{"binding_id":"`+testBinding+`"}`))
	if inspect.Terminal != "failed" || inspect.Code != "binding_not_found" {
		t.Fatalf("inspect=%+v", inspect)
	}
	spawn := handler.Handle(authorizedContext(), command("worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`))
	if spawn.Terminal != "outcome_unknown" || spawn.Code != "native_response_lost" {
		t.Fatalf("spawn=%+v", spawn)
	}
	recorder.outcome = service.Outcome{Terminal: "succeeded"}
	invalid := handler.Handle(authorizedContext(), command("worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`))
	if invalid.Terminal != "failed" || invalid.Code != "internal_error" {
		t.Fatalf("invalid native outcome=%+v", invalid)
	}
	fatal := errors.New("terminal persistence is ambiguous")
	recorder.outcome = service.Outcome{Fatal: fatal}
	aborted := handler.Handle(authorizedContext(), command("worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`))
	if !errors.Is(aborted.Fatal, fatal) || aborted.Terminal != "" {
		t.Fatalf("fatal native outcome was converted: %+v", aborted)
	}
	recorder.outcome = service.Outcome{Terminal: "failed", Code: "bad", Summary: "bad", Fatal: fatal}
	malformedFatal := handler.Handle(authorizedContext(), command("worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`))
	if !errors.Is(malformedFatal.Fatal, fatal) || malformedFatal.Terminal != "" || malformedFatal.Code != "" {
		t.Fatalf("malformed fatal outcome became reportable: %+v", malformedFatal)
	}
	handler.Queries = queryStore{err: errors.New("database unavailable")}
	list := handler.Handle(authorizedContext(), command("worker.list", false, `{}`))
	if list.Terminal != "failed" || list.Code != "internal_error" {
		t.Fatalf("list=%+v", list)
	}
}

func command(operation string, destructive bool, arguments string) teamup.Command {
	version := 1
	if operation == "worker.spawn" {
		version = 3
	}
	if operation == "worker.enroll" {
		version = 4
	}
	result := teamup.Command{
		ID: testCommand, OperationID: operation, OperationVersion: version,
		Destructive: destructive, Arguments: json.RawMessage(arguments), RequesterRole: "operator",
	}
	// The core issues effect authority for the commands that create a room
	// effect, and only those.
	if operation == "worker.spawn" || operation == "worker.enroll" || operation == "controller.acquire" {
		result.EffectAuthority = &teamup.EffectAuthority{CommandID: testCommand, Epoch: 1}
	}
	return result
}

func fixtureBinding() store.Binding {
	now := time.Date(2026, 9, 20, 22, 0, 0, 0, time.UTC)
	return store.Binding{
		ID: testBinding, OriginCommandID: testCommand, ProfileID: "default", Revision: 7,
		BindingState: "managed", ConversationState: "available", ControllerState: "ready",
		TurnState: "idle", AttachmentState: "online", AvailabilityCode: "ready",
		AdapterID: "codex-app-server", AdapterVersion: "0.153.4", SubjectNamespace: "codex",
		CreatedAt: now, UpdatedAt: now,
	}
}

func (source queryStore) BindingRemoval(context.Context, string) (*store.RemovalView, error) {
	return nil, nil
}

func (source queryStore) RecoveryStates(context.Context, []string) (map[string]*store.Recovery, error) {
	return map[string]*store.Recovery{}, nil
}

// The core issues effect authority to exactly the commands that create a room
// effect; the handler refuses a creating command without it and any other
// command with it, before reserving anything.
func TestHandlerRequiresEffectAuthorityExactlyForCreatingCommands(t *testing.T) {
	for _, test := range []struct {
		operation   string
		destructive bool
		arguments   string
		creates     bool
	}{
		{"worker.spawn", true, `{"harness_id":"codex","profile_id":"default"}`, true},
		{"worker.enroll", true, `{"harness_id":"codex","profile_id":"default","native_conversation_id":"00000000-0000-7000-8000-000000000002"}`, true},
		{"controller.acquire", true, `{"binding_id":"` + testBinding + `","expected_revision":7}`, true},
		{"controller.release", true, `{"binding_id":"` + testBinding + `","expected_revision":7}`, false},
	} {
		t.Run(test.operation, func(t *testing.T) {
			handler := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: &mutationRecorder{outcome: service.Outcome{Terminal: "succeeded", Result: map[string]any{}}}}
			missing := command(test.operation, test.destructive, test.arguments)
			missing.EffectAuthority = nil
			extra := command(test.operation, test.destructive, test.arguments)
			extra.EffectAuthority = &teamup.EffectAuthority{CommandID: testCommand, Epoch: 1}
			foreign := command(test.operation, test.destructive, test.arguments)
			foreign.EffectAuthority = &teamup.EffectAuthority{CommandID: "cmd_zzzzzzzzzzzzzzzzzzzzzzzzzz", Epoch: 1}
			if outcome := handler.Handle(authorizedContext(), missing); (outcome.Code == "invalid_command") != test.creates {
				t.Fatalf("missing authority: %+v", outcome)
			}
			if outcome := handler.Handle(authorizedContext(), extra); (outcome.Code == "invalid_command") != !test.creates {
				t.Fatalf("authority on %s: %+v", test.operation, outcome)
			}
			if test.creates {
				if outcome := handler.Handle(authorizedContext(), foreign); outcome.Code != "invalid_command" {
					t.Fatalf("another command's authority: %+v", outcome)
				}
			}
		})
	}
}
