package manager

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestReviewB4R2D9IsNotProofOfWorkerStopBeforeDelete(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, runtime := disposalManager(t, true)
	const command = "cmd_review_live_old_worker"
	snapshot, err := encodeCodexProfileSnapshot(config.Profile{Adapter: config.CodexAdapterID, Model: "luna", ReasoningEffort: "low", Sandbox: "danger-full-access"}, "", disposeStore)
	if err != nil {
		t.Fatal(err)
	}
	request := holdsSpawn(command)
	request.ProfileSnapshot = snapshot
	b, _, _, err := s.CreateSpawn(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.processObserver.ProcRoot, "301"), 0700); err != nil {
		t.Fatal(err)
	}
	writeControllerStat(t, m.processObserver, 900)
	identity, err := m.processObserver.Capture(301)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordNativeProcess(ctx, b.ID, command, identity); err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, command, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(ctx, command, "codex", disposeThread); err != nil {
		t.Fatal(err)
	}
	member := "member-" + command
	b, err = s.Complete(ctx, command, "succeeded", store.Patch{MemberID: &member})
	if err != nil {
		t.Fatal(err)
	}
	m.processObserver.SignalGroup = func(int, syscall.Signal) error { return syscall.EPERM }
	const control = "ctl_0123456789abcdefghjkmnpq21"
	removeConversation(t, m, "cmd_0123456789abcdefghjkmnpq21", b, "delete")
	_ = m.RunRemovalPass(ctx)
	if runtime.calls != 0 {
		t.Fatal("setup: delete ran before failed stop")
	}
	links, err := s.ObligationLinks(ctx, control, 1)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	for _, link := range links {
		if link.Kind == store.ResourceProcess {
			if err := s.CloseUnresolved(ctx, control, 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
			closed = true
		}
	}
	if !closed {
		t.Fatal("setup: no worker process link")
	}
	_ = m.RunRemovalPass(ctx)
	if runtime.calls != 0 {
		t.Fatalf("D9-closed, still-live worker was treated as stopped before destructive RPC: effects=%d", runtime.calls)
	}
}
