package claudeadapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/google/uuid"
)

func writeConversation(t *testing.T, dir, id string) (string, string) {
	t.Helper()
	transcript := filepath.Join(dir, id+".jsonl")
	children := filepath.Join(dir, id)
	for _, path := range []string{
		transcript,
		filepath.Join(children, "subagents", "agent-x.jsonl"),
		filepath.Join(children, "subagents", "agent-x.meta.json"),
		filepath.Join(children, "tool-results", "x"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return transcript, children
}

func assertConversationPaths(t *testing.T, exists bool, paths ...string) {
	t.Helper()
	for _, path := range paths {
		_, err := os.Lstat(path)
		if exists && err != nil || !exists && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("path %q: want exists=%t, stat error=%v", path, exists, err)
		}
	}
}

func TestDeleteSessionRequiresStop(t *testing.T) {
	project := t.TempDir()
	config := t.TempDir()
	native := &fakeNative{done: make(chan struct{})}
	a := &Adapter{Project: adaptertest.Project(t, project), ConfigDir: config, Launch: func(_ context.Context, _ claude.LaunchOptions) (Native, error) {
		return native, nil
	}}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	transcript, children := writeConversation(t, filepath.Join(config, "projects", folderSlug(project)), subject.Value)
	if _, err := a.Start(t.Context(), adapter.Launch{Subject: subject, Folder: project}); err != nil {
		t.Fatal(err)
	}
	defer a.Stop(t.Context(), subject)
	if err := a.DeleteSession(t.Context(), subject); err == nil {
		t.Error("DeleteSession succeeded while the process was running")
	}
	assertConversationPaths(t, true, transcript, children,
		filepath.Join(children, "subagents", "agent-x.jsonl"),
		filepath.Join(children, "tool-results", "x"))
	if err := a.Stop(t.Context(), subject); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteSession(t.Context(), subject); err != nil {
		t.Fatalf("DeleteSession after Stop: %v", err)
	}
	assertConversationPaths(t, false, transcript, children)
}

func TestDeleteSessionOnlyItsFiles(t *testing.T) {
	a := &Adapter{Project: "/preferred/project", ConfigDir: t.TempDir()}
	projects := filepath.Join(a.ConfigDir, "projects")
	preferred := filepath.Join(projects, folderSlug(a.Project))
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	transcript, children := writeConversation(t, preferred, subject.Value)
	otherTranscript, otherChildren := writeConversation(t, preferred, uuid.NewString())
	duplicateTranscript, duplicateChildren := writeConversation(t, filepath.Join(projects, "!earlier"), subject.Value)
	bad := adapter.Subject{Namespace: Namespace, Value: "../invalid"}
	badTranscript, badChildren := writeConversation(t, preferred, bad.Value)
	if err := a.DeleteSession(t.Context(), bad); err == nil {
		t.Error("DeleteSession accepted a non-UUID subject")
	}
	assertConversationPaths(t, true, transcript, children, badTranscript, badChildren, otherTranscript, otherChildren, duplicateTranscript, duplicateChildren)
	if err := a.DeleteSession(t.Context(), subject); err != nil {
		t.Fatal(err)
	}
	assertConversationPaths(t, false, transcript, children)
	assertConversationPaths(t, true, badTranscript, badChildren, otherTranscript, otherChildren, duplicateTranscript, duplicateChildren)
}

func TestDeleteSessionFallbackAndAlreadyGone(t *testing.T) {
	a := &Adapter{Project: "/another/project", ConfigDir: t.TempDir()}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	transcript, children := writeConversation(t, filepath.Join(a.ConfigDir, "projects", "another-project"), subject.Value)
	for i := 1; i <= 2; i++ {
		if err := a.DeleteSession(t.Context(), subject); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		assertConversationPaths(t, false, transcript, children)
	}
}

func TestDeleteSessionKeepsFallbackTranscriptOnPartialFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix directory write permission bits to inject removal failure")
	}
	if os.Geteuid() == 0 {
		t.Skip("requires directory write permissions to be enforced")
	}
	a := &Adapter{Project: "/another/project", ConfigDir: t.TempDir()}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	transcript, children := writeConversation(t, filepath.Join(a.ConfigDir, "projects", "another-project"), subject.Value)
	blocked := filepath.Join(children, "subagents")
	if err := os.Chmod(blocked, 0500); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(blocked, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	}()
	if err := a.DeleteSession(t.Context(), subject); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("DeleteSession error = %v, want permission denied", err)
	}
	assertConversationPaths(t, true, transcript, filepath.Join(blocked, "agent-x.jsonl"))
	if err := os.Chmod(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteSession(t.Context(), subject); err != nil {
		t.Fatal(err)
	}
	assertConversationPaths(t, false, transcript, children)
}

func TestDeleteSessionMissingProjectsIsAlreadyGone(t *testing.T) {
	a := &Adapter{ConfigDir: t.TempDir()}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	if err := a.DeleteSession(t.Context(), subject); err != nil {
		t.Fatal(err)
	}
	assertConversationPaths(t, false, filepath.Join(a.ConfigDir, "projects"))
}

func TestDeleteSessionCapability(t *testing.T) {
	caps := (&Adapter{}).Static()
	if !slices.Equal(caps.RemoveOptions, []string{"keep", "delete"}) {
		t.Errorf("RemoveOptions = %v, want keep and delete", caps.RemoveOptions)
	}
}

func TestDeleteSessionRemovesOnlyPreferredOrphan(t *testing.T) {
	a := &Adapter{Project: "/host-root", ConfigDir: t.TempDir()}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	folder := "/stored/worker"
	projects := filepath.Join(a.ConfigDir, "projects")
	preferred := filepath.Join(projects, folderSlug(folder), subject.Value)
	other := filepath.Join(projects, "another-project", subject.Value)
	for _, path := range []string{preferred, other} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.DeleteSessionInFolder(t.Context(), subject, folder); err != nil {
		t.Fatal(err)
	}
	assertConversationPaths(t, false, preferred)
	assertConversationPaths(t, true, other)
}

func TestDeleteSessionReturnsLookupIOError(t *testing.T) {
	a := &Adapter{ConfigDir: t.TempDir()}
	projects := filepath.Join(a.ConfigDir, "projects")
	if err := os.WriteFile(projects, nil, 0600); err != nil {
		t.Fatal(err)
	}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	var pathErr *os.PathError
	if err := a.DeleteSession(t.Context(), subject); !errors.As(err, &pathErr) || pathErr.Path != projects {
		t.Fatalf("DeleteSession error = %v, want path error for %q", err, projects)
	}
}
