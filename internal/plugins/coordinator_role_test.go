package plugins

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// newCallerFixture serves one "echo" operation whose manifest and publication
// both name callers.
func newCallerFixture(t *testing.T, callers ...CallerRole) (*projectRepositoryFixture, *Host) {
	t.Helper()
	fixture := newProjectRepositoryFixture(t)
	fixture.repository.entropy = rand.Reader
	manifestCallers := make([]any, 0, len(callers))
	for _, caller := range callers {
		manifestCallers = append(manifestCallers, string(caller))
	}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["operations"] = []any{map[string]any{
			"id": "echo", "version": float64(1), "description": "Echo a value.", "destructive": false,
			"allowed_callers": manifestCallers,
			"input_schema":    map[string]any{"type": "object"},
			"result_schema":   map[string]any{"type": "object"},
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(fixture.repository, HostConfig{
		ProjectID: fixture.store.ProjectID(), SocketPath: filepath.Join(t.TempDir(), "teamup.sock"),
		Now: func() time.Time { return fixture.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	host.processes[bootstrap.PluginID] = &ownedProcess{
		pluginID: bootstrap.PluginID, serviceID: bootstrap.ServiceID, sessionID: bootstrap.Issued.Session.ID,
		state: RuntimeRunning, operations: cloneOperations(bootstrap.Operations),
	}
	ready := true
	if _, err := host.PublishService(context.Background(), bootstrap.Issued.Handle, bootstrap.ServiceID, ServicePublicationRequest{
		Ready: &ready, Operations: []PublishedOperation{{ID: "echo", Version: 1, AllowedCallers: callers}},
	}); err != nil {
		t.Fatal(err)
	}
	return fixture, host
}

func setAgentProfile(t *testing.T, fixture *projectRepositoryFixture, agent session.Session, profile string) {
	t.Helper()
	if _, err := fixture.store.DB().Exec(`UPDATE agent_members SET profile=? WHERE member_id=?`, profile, agent.ActingMemberID); err != nil {
		t.Fatal(err)
	}
}

func invokeEcho(host *Host, fixture *projectRepositoryFixture, actor session.Session, key string) (SubmitServiceCommandResult, error) {
	return host.SubmitServiceCommand(context.Background(), actor, fixture.serviceID(), SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{}`), IdempotencyKey: key,
	})
}

func (fixture *projectRepositoryFixture) serviceID() string {
	var id string
	_ = fixture.store.DB().QueryRow(`SELECT service_id FROM plugin_enablements WHERE plugin_id=?`, projectRepositoryPluginID).Scan(&id)
	return id
}

// Core resolves the coordinator role from the member's profile after the
// ordinary agent-session checks, and records it on the command.
func TestCoordinatorRoleIsResolvedFromTheProfileAndRecorded(t *testing.T) {
	for _, tc := range []struct {
		name      string
		callers   []CallerRole
		profile   string
		wantRole  CallerRole
		forbidden bool
	}{
		{"worker on an agent operation", []CallerRole{CallerAgent}, "worker", CallerAgent, false},
		{"coordinator on an agent operation", []CallerRole{CallerAgent}, "coordinator", CallerCoordinator, false},
		{"coordinator on a coordinator operation", []CallerRole{CallerCoordinator}, "coordinator", CallerCoordinator, false},
		{"worker refused by a coordinator operation", []CallerRole{CallerCoordinator}, "worker", "", true},
		{"coordinator refused by an operator operation", []CallerRole{CallerOperator}, "coordinator", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, host := newCallerFixture(t, tc.callers...)
			agent := addServiceCommandAgent(t, fixture, 0x51)
			setAgentProfile(t, fixture, agent, tc.profile)
			created, err := invokeEcho(host, fixture, agent, "role-key")
			if tc.forbidden {
				if !errors.Is(err, ErrServiceCommandForbidden) {
					t.Fatalf("invoke = %#v, %v; want forbidden", created, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if created.Command.RequesterRole != tc.wantRole || created.Command.RequesterMemberID != agent.ActingMemberID {
				t.Fatalf("recorded requester = %q %q, want %q %q", created.Command.RequesterRole, created.Command.RequesterMemberID, tc.wantRole, agent.ActingMemberID)
			}
			// Durable events keep the session role: a coordinator is an agent.
			var actorRole string
			if err := fixture.store.DB().QueryRow(`SELECT actor_role FROM durable_events WHERE event_type='service.command.accepted' AND affected_entity_id=?`, created.Command.ID).Scan(&actorRole); err != nil {
				t.Fatal(err)
			}
			if actorRole != "agent" {
				t.Fatalf("event actor role = %q, want agent", actorRole)
			}
			// An exact replay returns the same command.
			replay, err := invokeEcho(host, fixture, agent, "role-key")
			if err != nil || !replay.Replayed || replay.Command.ID != created.Command.ID {
				t.Fatalf("replay = %#v, %v", replay, err)
			}
		})
	}
}

// A stale session or a dismissed member is forbidden before any role is
// resolved, never downgraded to a plain agent.
func TestStaleOrDismissedCoordinatorIsForbiddenNotDowngraded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(t *testing.T, fixture *projectRepositoryFixture, agent session.Session)
	}{
		{"stale session", func(t *testing.T, fixture *projectRepositoryFixture, agent session.Session) {
			newer := addServiceCommandAgent(t, fixture, 0x61)
			if _, err := fixture.store.DB().Exec(`UPDATE agent_members SET current_session_id=NULL WHERE member_id=?`, newer.ActingMemberID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.store.DB().Exec(`UPDATE logical_sessions SET acting_member_id=? WHERE session_id=?`, agent.ActingMemberID, newer.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.store.DB().Exec(`UPDATE agent_members SET current_session_id=? WHERE member_id=?`, newer.ID, agent.ActingMemberID); err != nil {
				t.Fatal(err)
			}
		}},
		{"dismissed member", func(t *testing.T, fixture *projectRepositoryFixture, agent session.Session) {
			if _, err := fixture.store.DB().Exec(`UPDATE members SET status='dismissed', dismissed_at_us=updated_at_us WHERE member_id=?`, agent.ActingMemberID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The operation admits plain agents, so a downgrade would succeed.
			fixture, host := newCallerFixture(t, CallerAgent, CallerCoordinator)
			agent := addServiceCommandAgent(t, fixture, 0x52)
			setAgentProfile(t, fixture, agent, "coordinator")
			tc.damage(t, fixture, agent)
			if created, err := invokeEcho(host, fixture, agent, "stale-key"); !errors.Is(err, ErrServiceCommandForbidden) {
				t.Fatalf("invoke = %#v, %v; want forbidden", created, err)
			}
			var commands int
			if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM plugin_service_commands`).Scan(&commands); err != nil || commands != 0 {
				t.Fatalf("commands = %d, %v", commands, err)
			}
		})
	}
}

// The admission transaction resolves the role again: a profile that changed
// after the operation was matched is refused, not recorded as the other role.
func TestProfileChangedAfterMatchingIsRefused(t *testing.T) {
	fixture, host := newCallerFixture(t, CallerCoordinator)
	agent := addServiceCommandAgent(t, fixture, 0x53)
	setAgentProfile(t, fixture, agent, "worker")
	prepared, err := prepareServiceCommandRequest(fixture.serviceID(), SubmitServiceCommandRequest{
		OperationID: "echo", OperationVersion: 1, Arguments: json.RawMessage(`{}`), IdempotencyKey: "changed-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	process := host.processes[projectRepositoryPluginID]
	operation := process.publication.Operations[0]
	_, err = fixture.repository.createServiceCommand(context.Background(), agent, prepared, commandContract{
		serviceID: fixture.serviceID(), serviceSessionID: process.sessionID, operation: operation,
		resultSchema: json.RawMessage(`{"type":"object"}`), callerRole: CallerCoordinator,
	})
	if !errors.Is(err, ErrServiceCommandForbidden) {
		t.Fatalf("admission after a profile change = %v", err)
	}
}

// A coordinator sees only its own commands, like any agent.
func TestCoordinatorSeesOnlyItsOwnCommands(t *testing.T) {
	fixture, host := newCallerFixture(t, CallerAgent, CallerOperator)
	if _, err := invokeEcho(host, fixture, fixture.actor, "operator-key"); err != nil {
		t.Fatal(err)
	}
	coordinator := addServiceCommandAgent(t, fixture, 0x54)
	setAgentProfile(t, fixture, coordinator, "coordinator")
	own, err := invokeEcho(host, fixture, coordinator, "own-key")
	if err != nil {
		t.Fatal(err)
	}
	page, err := fixture.repository.ListServiceCommands(context.Background(), coordinator, 0, 0)
	if err != nil || len(page.Commands) != 1 || page.Commands[0].ID != own.Command.ID {
		t.Fatalf("coordinator list = %#v, %v", page, err)
	}
	operatorPage, err := fixture.repository.ListServiceCommands(context.Background(), fixture.actor, 0, 0)
	if err != nil || len(operatorPage.Commands) != 2 {
		t.Fatalf("operator list = %#v, %v", operatorPage, err)
	}
	if _, err := fixture.repository.GetServiceCommand(context.Background(), coordinator, operatorPage.Commands[0].ID); !errors.Is(err, ErrServiceCommandNotFound) {
		t.Fatalf("coordinator read of another command = %v", err)
	}
}

// A manifest may name the coordinator caller; an unknown role stays refused.
func TestManifestAcceptsTheCoordinatorCaller(t *testing.T) {
	value := validManifestValue("plugin")
	value["operations"].([]any)[0].(map[string]any)["allowed_callers"] = []any{"coordinator", "operator"}
	manifest, err := decodeManifest(marshalManifest(t, value))
	if err != nil {
		t.Fatal(err)
	}
	if callers := manifest.Operations[0].AllowedCallers; len(callers) != 2 || callers[0] != CallerCoordinator {
		t.Fatalf("callers = %v", callers)
	}
}
