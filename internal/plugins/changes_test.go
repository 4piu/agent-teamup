package plugins

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

var permissiveChangeDeclaration = []PublishedResource{{Type: "binding", IDPattern: `^.*$`, MaxActive: 1000}}

func changeTestSession(t *testing.T, fixture *projectRepositoryFixture) (ServiceSession, ServiceBootstrap) {
	t.Helper()
	if _, err := fixture.repository.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := fixture.repository.AuthenticateService(context.Background(), bootstrap.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.markServiceReady(context.Background(), auth); err != nil {
		t.Fatal(err)
	}
	return auth, bootstrap
}

func TestServiceChangesRevisionGenerationTombstoneAndAtomicQuota(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	declarations := []PublishedResource{{Type: "binding", IDPattern: `^bnd_[a-z0-9]+$`, MaxActive: 2}}
	publish := func(changes ...ServiceChange) (ServiceChangesResult, error) {
		return fixture.repository.publishServiceChanges(context.Background(), auth, declarations, ServiceChangesRequest{Changes: changes})
	}
	first, err := publish(ServiceChange{ResourceType: "binding", ResourceID: "bnd_a", Revision: 7})
	if err != nil || first.Results[0].Status != "applied" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	result, err := publish(ServiceChange{ResourceType: "binding", ResourceID: "bnd_a", Revision: 7}, ServiceChange{ResourceType: "binding", ResourceID: "bnd_b", Revision: 1, Tombstone: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Results[0].Status != "duplicate" || result.Results[1].Status != "applied" {
		t.Fatalf("result=%+v", result)
	}
	result, err = publish(ServiceChange{ResourceType: "binding", ResourceID: "bnd_a", Revision: 6})
	if err != nil || result.Results[0].Status != "stale" {
		t.Fatalf("stale=%+v err=%v", result, err)
	}
	before := result.AcceptedThroughSequence
	if _, err = publish(ServiceChange{ResourceType: "binding", ResourceID: "bnd_c", Revision: 1}); !errors.Is(err, ErrResourceQuotaExceeded) {
		t.Fatalf("quota err=%v", err)
	}
	var count int
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM service_resources`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	var watermark int64
	if err := fixture.store.DB().QueryRow(`SELECT next-1 FROM project_sequence`).Scan(&watermark); err != nil || watermark != before {
		t.Fatalf("watermark=%d before=%d err=%v", watermark, before, err)
	}
}

func TestServiceChangesRejectDuplicateTupleAndIDsOver128Bytes(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	publish := func(changes ...ServiceChange) error {
		_, err := fixture.repository.publishServiceChanges(context.Background(), auth, permissiveChangeDeclaration, ServiceChangesRequest{Changes: changes})
		return err
	}
	if err := publish(
		ServiceChange{ResourceType: "binding", ResourceID: "same", Revision: 1},
		ServiceChange{ResourceType: "binding", ResourceID: "same", Revision: 2},
	); !errors.Is(err, ErrServiceChangeInvalid) {
		t.Fatalf("duplicate tuple error = %v", err)
	}
	for name, id := range map[string]string{
		"ascii":     strings.Repeat("a", 129),
		"multibyte": strings.Repeat("é", 65),
	} {
		t.Run(name, func(t *testing.T) {
			if err := publish(ServiceChange{ResourceType: "binding", ResourceID: id, Revision: 1}); !errors.Is(err, ErrServiceChangeInvalid) {
				t.Fatalf("129+ byte ID error = %v", err)
			}
		})
	}
}

func TestServiceChangesRejectBatchAndDeclaredGrammarViolations(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	declarations := []PublishedResource{{Type: "binding", IDPattern: `^bnd_[a-z]+$`, MaxActive: 1000}}
	changes := make([]ServiceChange, 101)
	for i := range changes {
		changes[i] = ServiceChange{ResourceType: "binding", ResourceID: "bnd_a", Revision: int64(i + 1)}
	}
	for name, request := range map[string]ServiceChangesRequest{
		"empty":       {},
		"over 100":    {Changes: changes},
		"bad grammar": {Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "wrong", Revision: 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := fixture.repository.publishServiceChanges(context.Background(), auth, declarations, request); !errors.Is(err, ErrServiceChangeInvalid) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := fixture.repository.publishServiceChanges(context.Background(), auth, declarations, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "other", ResourceID: "bnd_a", Revision: 1}}}); !errors.Is(err, ErrResourceTypeUndeclared) {
		t.Fatalf("undeclared type error = %v", err)
	}
}

func TestServiceChangeAdmissionRefundsPostPreflightFailure(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	ctx, cancel := context.WithCancel(context.Background())
	capacity := 1
	_, err := fixture.repository.publishServiceChangesAdmitted(ctx, auth, permissiveChangeDeclaration,
		ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "refund", Revision: 1}}},
		func() (func(bool), error) {
			capacity--
			cancel()
			return func(committed bool) {
				if !committed {
					capacity++
				}
			}, nil
		})
	if err == nil || capacity != 1 {
		t.Fatalf("post-preflight failure = %v, capacity=%d", err, capacity)
	}
}

func TestServiceGenerationPersistsAcrossCoreRestart(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, bootstrap := changeTestSession(t, fixture)
	manager, err := session.NewManager("server-test-instance-2", session.Config{
		Clock:   projectRepositoryClock(func() time.Time { return fixture.now }),
		Entropy: bytes.NewReader(bytes.Repeat([]byte{7, 9, 11, 13}, 1024)),
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewProjectRepository(fixture.store, fixture.registry, "server-test-instance-2", ProjectRepositoryConfig{
		Now: func() time.Time { return fixture.now }, Entropy: bytes.NewReader(bytes.Repeat([]byte{3, 5, 7, 11}, 1024)), ServiceSessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.AuthenticateService(context.Background(), bootstrap.Issued.Handle); err == nil {
		t.Fatal("old service handle authenticated after core restart")
	}
	next, err := restarted.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchServerStart)
	if err != nil {
		t.Fatal(err)
	}
	if next.Generation != auth.Generation+1 {
		t.Fatalf("generation after restart = %d, want %d", next.Generation, auth.Generation+1)
	}
	if _, err := restarted.publishServiceChanges(context.Background(), auth, permissiveChangeDeclaration, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "old", Revision: 1}}}); !errors.Is(err, ErrServiceChangeFence) {
		t.Fatalf("old generation publication error = %v", err)
	}
}

func TestDisableRollsBackUninstallAndRegisterDeletionTogether(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	if _, err := fixture.repository.publishServiceChanges(context.Background(), auth, permissiveChangeDeclaration, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "kept", Revision: 1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.DB().Exec(`CREATE TRIGGER reject_service_resource_delete BEFORE DELETE ON service_resources BEGIN SELECT RAISE(ABORT, 'delete rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("disable succeeded despite injected register deletion failure")
	}
	stored, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID)
	if err != nil || !stored.Enabled {
		t.Fatalf("enablement after rollback = %#v, %v", stored, err)
	}
	var state string
	var resources, uninstallEvents int
	if err := fixture.store.DB().QueryRow(`SELECT runtime_state FROM plugin_service_generations WHERE service_id=?`, auth.ServiceID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM service_resources WHERE service_id=?`, auth.ServiceID).Scan(&resources); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE affected_entity_id=? AND lifecycle_state='uninstalled'`, auth.ServiceID).Scan(&uninstallEvents); err != nil {
		t.Fatal(err)
	}
	if state != "ready" || resources != 1 || uninstallEvents != 0 {
		t.Fatalf("partial uninstall survived rollback: state=%q resources=%d events=%d", state, resources, uninstallEvents)
	}
}

func TestCommittedServiceChangeWakesAfterCallerCancellation(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	ctx, cancel := context.WithCancel(context.Background())
	woke := make(chan struct{}, 1)
	fixture.repository.onDurableEventCommitted = func() {
		var count int
		if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM service_resources WHERE resource_id='committed'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("wake preceded commit: count=%d err=%v", count, err)
		}
		cancel()
		woke <- struct{}{}
	}
	if _, err := fixture.repository.publishServiceChanges(ctx, auth, permissiveChangeDeclaration, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "committed", Revision: 1}}}); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("context error = %v", ctx.Err())
	}
	select {
	case <-woke:
	default:
		t.Fatal("committed change did not wake")
	}
}

func TestServiceChangesNewGenerationSupersedesAnyRevisionAndReadyRetiresOld(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, bootstrap := changeTestSession(t, fixture)
	declarations := []PublishedResource{{Type: "binding", IDPattern: `^bnd_[a-z0-9]+$`, MaxActive: 2}}
	if _, err := fixture.repository.publishServiceChanges(context.Background(), auth, declarations, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "bnd_a", Revision: 900}}}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.RevokeServiceSession(context.Background(), auth.ServiceID, "operator_stop"); err != nil {
		t.Fatal(err)
	}
	second, err := fixture.repository.IssueServiceSession(context.Background(), projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	auth2, err := fixture.repository.AuthenticateService(context.Background(), second.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if auth2.Generation != auth.Generation+1 {
		t.Fatalf("generation=%d old=%d", auth2.Generation, auth.Generation)
	}
	if _, err := fixture.repository.publishServiceChanges(context.Background(), auth2, declarations, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "bnd_a", Revision: 1}}}); !errors.Is(err, ErrServiceNotReady) {
		t.Fatalf("before ready err=%v", err)
	}
	if err := fixture.repository.markServiceReady(context.Background(), auth2); err != nil {
		t.Fatal(err)
	}
	result, err := fixture.repository.publishServiceChanges(context.Background(), auth2, declarations, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "bnd_a", Revision: 1}}})
	if err != nil || result.Results[0].Status != "applied" {
		t.Fatalf("result=%+v err=%v first=%s", result, err, bootstrap.ServiceID)
	}
	var generation, revision, retired int64
	if err := fixture.store.DB().QueryRow(`SELECT generation,revision,retired FROM service_resources WHERE resource_id='bnd_a'`).Scan(&generation, &revision, &retired); err != nil || generation != auth2.Generation || revision != 1 || retired != 0 {
		t.Fatalf("row=%d/%d/%d err=%v", generation, revision, retired, err)
	}
}

func TestServiceLifecyclePersistsTransitionsAndUninstallDeletesRegister(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	auth, _ := changeTestSession(t, fixture)
	var transitions int
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE event_type IN ('service.runtime.updated','service.resources.reset') AND affected_entity_id=?`, auth.ServiceID).Scan(&transitions); err != nil || transitions != 3 {
		t.Fatalf("initial lifecycle events=%d err=%v", transitions, err)
	}
	if err := fixture.repository.recordRuntimeState(context.Background(), auth.ServiceID, auth.Generation, "stale"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.markServiceReady(context.Background(), auth); err != nil {
		t.Fatal(err)
	}
	declarations := []PublishedResource{{Type: "binding", IDPattern: `^bnd_[a-z0-9]+$`, MaxActive: 2}}
	if _, err := fixture.repository.publishServiceChanges(context.Background(), auth, declarations, ServiceChangesRequest{Changes: []ServiceChange{{ResourceType: "binding", ResourceID: "bnd_a", Revision: 1, Tombstone: true}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.Disable(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	var resources int
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM service_resources WHERE service_id=?`, auth.ServiceID).Scan(&resources); err != nil || resources != 0 {
		t.Fatalf("resources=%d err=%v", resources, err)
	}
	var state string
	if err := fixture.store.DB().QueryRow(`SELECT runtime_state FROM plugin_service_generations WHERE service_id=?`, auth.ServiceID).Scan(&state); err != nil || state != "uninstalled" {
		t.Fatalf("state=%q err=%v", state, err)
	}
	if err := fixture.store.DB().QueryRow(`SELECT count(*) FROM durable_events WHERE event_type='service.runtime.updated' AND lifecycle_state='uninstalled' AND affected_entity_id=?`, auth.ServiceID).Scan(&transitions); err != nil || transitions != 1 {
		t.Fatalf("uninstall events=%d err=%v", transitions, err)
	}
}
