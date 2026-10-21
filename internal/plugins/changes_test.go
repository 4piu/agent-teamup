package plugins

import (
	"context"
	"errors"
	"testing"
)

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
