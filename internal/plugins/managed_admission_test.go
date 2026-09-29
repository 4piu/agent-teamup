package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestManagedAdapterDeclarationIsLiveAndIndependentOfBYOC(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	adapter := ManagedAdapter{AdapterID: "fixture.managed", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1"}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["managed_adapters"] = []any{map[string]any{
			"adapter_id": adapter.AdapterID, "adapter_version": adapter.AdapterVersion,
			"subject_namespace": adapter.SubjectNamespace,
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	called := 0
	issue := func() error { called++; return nil }
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, false, issue); !errors.Is(err, chat.ErrForbidden) || called != 0 {
		t.Fatalf("unapproved managed admission: error=%v called=%d", err, called)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	newManifest, _ := writeRegistryTestManifest(t,
		testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, "2.0.0"),
		projectRepositoryPluginID, "2.0.0", "")
	selectTestBundle(t, fixture.registry, newManifest)
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, false, issue); err != nil || called != 1 {
		t.Fatalf("pinned managed admission after selection: error=%v called=%d", err, called)
	}
	if _, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, false, issue); !errors.Is(err, chat.ErrForbidden) || called != 1 {
		t.Fatalf("disabled managed admission: error=%v called=%d", err, called)
	}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, true, issue); err != nil || called != 2 {
		t.Fatalf("BYOC admission after managed disable: error=%v called=%d", err, called)
	}
}

func TestManagedAdmissionAndDisableCommitSerialize(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	adapter := ManagedAdapter{AdapterID: "fixture.managed", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1"}
	mutateStatusManifest(t, fixture.manifest, func(document map[string]any) {
		document["managed_adapters"] = []any{map[string]any{
			"adapter_id": adapter.AdapterID, "adapter_version": adapter.AdapterVersion,
			"subject_namespace": adapter.SubjectNamespace,
		}}
	})
	selectTestBundle(t, fixture.registry, fixture.manifest)
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	admissionDone := make(chan error, 1)
	go func() {
		admissionDone <- fixture.repository.AdmitAgentBootstrap(ctx, adapter, false, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("managed admission did not reach session creation")
	}
	disableDone := make(chan error, 1)
	go func() {
		_, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID)
		disableDone <- err
	}()
	select {
	case err := <-disableDone:
		t.Fatalf("disable committed before admission completed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-admissionDone; err != nil {
		t.Fatal(err)
	}
	if err := <-disableDone; err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, false, func() error {
		t.Fatal("post-disable admission executed")
		return nil
	}); !errors.Is(err, chat.ErrForbidden) {
		t.Fatalf("post-disable admission error = %v", err)
	}
}
