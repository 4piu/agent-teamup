package plugins

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestHostDirectoryUsesRunningPinAndLiveSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["display_name"] = "Running host"
		document["managed_adapters"] = []any{map[string]any{
			"adapter_id": "claude-stream-json", "adapter_version": "1.0.0", "subject_namespace": "claude-code-session-v1",
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(fixture.repository, HostConfig{ProjectID: fixture.store.ProjectID(), SocketPath: "/unused/teamup.sock", Now: func() time.Time { return fixture.now }})
	if err != nil {
		t.Fatal(err)
	}
	if got := host.ConnectedHosts(); len(got) != 0 {
		t.Fatalf("unlaunched registration is a host: %#v", got)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	want := HostInfo{ServiceID: bootstrap.ServiceID, PluginID: projectRepositoryPluginID, DisplayName: "Running host",
		Adapters: []HostAdapter{{AdapterID: "claude-stream-json", AdapterVersion: "1.0.0", SubjectNamespace: "claude-code-session-v1"}}}
	// A new selection is prospective until the process restarts.
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["display_name"] = "Selected non-host"
		delete(document, "managed_adapters")
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	assertHost := func() {
		t.Helper()
		got, ok := host.HostBySession(bootstrap.Issued.Session.ID)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("session host = %#v, %v; want running pin %#v", got, ok, want)
		}
		got.Adapters[0].SubjectNamespace = "caller mutation"
		if got := host.ConnectedHosts(); !reflect.DeepEqual(got, []HostInfo{want}) {
			t.Fatalf("connected hosts = %#v", got)
		}
	}
	assertHost()
	if err := fixture.repository.RevokeServiceSession(ctx, bootstrap.ServiceID, "test_stop"); err != nil {
		t.Fatal(err)
	}
	if _, ok := host.HostBySession(bootstrap.Issued.Session.ID); ok {
		t.Fatal("revoked session remains a connected host")
	}
	if got := host.ConnectedHosts(); len(got) != 0 {
		t.Fatalf("revoked host listed: %#v", got)
	}
	if got, ok := host.Host(bootstrap.ServiceID); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("disconnected pinned host = %#v, %v", got, ok)
	}
}

func TestHostDirectoryRejectsNonHostAndExpiredSession(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	bootstrap, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested)
	if err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(fixture.repository, HostConfig{ProjectID: fixture.store.ProjectID(), SocketPath: "/unused/teamup.sock", Now: func() time.Time { return fixture.now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := host.HostBySession(bootstrap.Issued.Session.ID); ok {
		t.Fatal("manifest without managed_adapters became a host")
	}
	if _, ok := host.Host(bootstrap.ServiceID); ok {
		t.Fatal("non-host returned by service ID")
	}
	fixture.repository.mu.Lock()
	pin := fixture.repository.servicePins[projectRepositoryPluginID]
	pin.manifest.ManagedAdapters = []ManagedAdapter{{AdapterID: "test-adapter", SubjectNamespace: "test-subject"}}
	fixture.repository.servicePins[projectRepositoryPluginID] = pin
	fixture.repository.mu.Unlock()
	fixture.now = bootstrap.Issued.Session.ExpiresAt
	if _, ok := host.HostBySession(bootstrap.Issued.Session.ID); ok || len(host.ConnectedHosts()) != 0 {
		t.Fatal("expired session remains a connected host before the reaper")
	}
	if _, ok := host.HostBySession("unknown-session"); ok {
		t.Fatal("unknown session became a host")
	}
}
