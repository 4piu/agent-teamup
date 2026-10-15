package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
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
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, issue); !errors.Is(err, chat.ErrForbidden) || called != 0 {
		t.Fatalf("unapproved managed admission: error=%v called=%d", err, called)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested); err != nil {
		t.Fatal(err)
	}
	newManifest, _ := writeRegistryTestManifest(t,
		testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, "2.0.0"),
		projectRepositoryPluginID, "2.0.0", "")
	selectTestBundle(t, fixture.registry, newManifest)
	wrongVersion := adapter
	wrongVersion.AdapterVersion = "2"
	if err := fixture.repository.AdmitAgentBootstrap(ctx, wrongVersion, issue); !errors.Is(err, chat.ErrForbidden) || called != 0 {
		t.Fatalf("managed adapter protocol version mismatch admitted: error=%v called=%d", err, called)
	}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, issue); err != nil || called != 1 {
		t.Fatalf("pinned managed admission after selection: error=%v called=%d", err, called)
	}
	if _, err := fixture.repository.Disable(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, issue); !errors.Is(err, chat.ErrForbidden) || called != 1 {
		t.Fatalf("disabled managed admission: error=%v called=%d", err, called)
	}
	byoc := ManagedAdapter{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1"}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, byoc, issue); err != nil || called != 2 {
		t.Fatalf("BYOC admission after managed disable: error=%v called=%d", err, called)
	}
}

func TestBuiltInManagedIdentitiesReservedWithoutSelectedManager(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	called := 0
	issue := func() error { called++; return nil }
	for _, known := range builtInManagedAdapters {
		for _, version := range []string{"1", "next"} {
			adapter := ManagedAdapter{AdapterID: known.adapterID, AdapterVersion: version, SubjectNamespace: known.subjectNamespace}
			if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, issue); !errors.Is(err, chat.ErrForbidden) {
				t.Fatalf("unselected built-in %s/%s version %s admitted: %v", known.adapterID, known.subjectNamespace, version, err)
			}
		}
		// The reservation is the exact identity pair, not a prefix or an
		// adapter-ID-only restriction on independent BYOC namespaces.
		byoc := ManagedAdapter{AdapterID: known.adapterID, AdapterVersion: "1", SubjectNamespace: "independent/session-v1"}
		if err := fixture.repository.AdmitAgentBootstrap(ctx, byoc, issue); err != nil {
			t.Fatalf("independent BYOC namespace for %s rejected: %v", known.adapterID, err)
		}
	}
	byoc := ManagedAdapter{AdapterID: "teamup.third-party", AdapterVersion: "1", SubjectNamespace: "codex"}
	if err := fixture.repository.AdmitAgentBootstrap(ctx, byoc, issue); err != nil {
		t.Fatalf("unrelated BYOC adapter rejected: %v", err)
	}
	if called != len(builtInManagedAdapters)+1 {
		t.Fatalf("issued %d BYOC sessions; want %d", called, len(builtInManagedAdapters)+1)
	}
}

func TestBuiltInManagedReservationMatchesShippedManager(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "plugins", "session-manager", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		ManagedAdapters []ManagedAdapter `json:"managed_adapters"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.ManagedAdapters) != len(builtInManagedAdapters) {
		t.Fatalf("built-in reservation has %d identities; shipped manager declares %d", len(builtInManagedAdapters), len(document.ManagedAdapters))
	}
	for _, declared := range document.ManagedAdapters {
		if !isBuiltInManagedAdapter(declared) {
			t.Fatalf("shipped managed identity %s/%s was not reserved", declared.AdapterID, declared.SubjectNamespace)
		}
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
	if _, err := fixture.repository.IssueServiceSession(ctx, projectRepositoryPluginID, LaunchRequested); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	admissionDone := make(chan error, 1)
	go func() {
		admissionDone <- fixture.repository.AdmitAgentBootstrap(ctx, adapter, func() error {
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
	if err := fixture.repository.AdmitAgentBootstrap(ctx, adapter, func() error {
		t.Fatal("post-disable admission executed")
		return nil
	}); !errors.Is(err, chat.ErrForbidden) {
		t.Fatalf("post-disable admission error = %v", err)
	}
}

func TestAgentEnrollmentNeverAdmitsManagedAdapters(t *testing.T) {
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
	enroll := func() error { called++; return nil }
	if err := fixture.repository.AdmitAgentEnrollment(ctx, adapter, enroll); !errors.Is(err, chat.ErrForbidden) || called != 0 {
		t.Fatalf("declared managed adapter joined while disabled: error=%v called=%d", err, called)
	}
	if _, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{}); err != nil {
		t.Fatal(err)
	}
	// Even an enabled service's managed adapter is acquired, never joined.
	if err := fixture.repository.AdmitAgentEnrollment(ctx, adapter, enroll); !errors.Is(err, chat.ErrForbidden) || called != 0 {
		t.Fatalf("enabled managed adapter joined: error=%v called=%d", err, called)
	}
	byoc := ManagedAdapter{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1"}
	if err := fixture.repository.AdmitAgentEnrollment(ctx, byoc, enroll); err != nil || called != 1 {
		t.Fatalf("BYOC enrollment: error=%v called=%d", err, called)
	}
	failure := errors.New("enroll failed")
	if err := fixture.repository.AdmitAgentEnrollment(ctx, byoc, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("enrollment error not returned: %v", err)
	}
}

func TestAgentEnrollmentAndEnablementCommitSerialize(t *testing.T) {
	fixture := newProjectRepositoryFixture(t)
	ctx := context.Background()
	byoc := ManagedAdapter{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1"}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	enrollDone := make(chan error, 1)
	enableDone := make(chan error, 1)
	enableStarted := false
	t.Cleanup(func() {
		releaseAll()
		for _, done := range []struct {
			name    string
			ch      chan error
			started bool
		}{{"enrollment", enrollDone, true}, {"enable", enableDone, enableStarted}} {
			if !done.started {
				continue
			}
			select {
			case <-done.ch:
			case <-time.After(5 * time.Second):
				t.Errorf("%s did not finish during cleanup", done.name)
			}
		}
	})
	go func() {
		enrollDone <- fixture.repository.AdmitAgentEnrollment(ctx, byoc, func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("enrollment did not reach its closure")
	}
	enableStarted = true
	go func() {
		_, err := fixture.repository.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{})
		enableDone <- err
	}()
	select {
	case err := <-enableDone:
		enableDone <- err
		t.Fatalf("enable committed while an enrollment closure was running: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseAll()
	select {
	case err := <-enrollDone:
		enrollDone <- err
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("enrollment did not finish")
	}
	select {
	case err := <-enableDone:
		enableDone <- err
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("enable did not finish after enrollment")
	}
}
