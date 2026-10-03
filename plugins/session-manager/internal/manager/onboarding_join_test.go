package manager

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type joiningAttachEvidence struct {
	*fakeEvidence
	started, cancelled, release, joined chan struct{}
}

func (evidence *joiningAttachEvidence) AwaitAttach(ctx context.Context) (codexproxy.AttachEvidence, error) {
	close(evidence.started)
	<-ctx.Done()
	close(evidence.cancelled)
	<-evidence.release
	close(evidence.joined)
	return codexproxy.AttachEvidence{}, ctx.Err()
}

type failedOnboardingController struct {
	*fakeNativeController
	attachStarted <-chan struct{}
}

func (controller *failedOnboardingController) StartOnboarding(ctx context.Context, _, _, _ string) (codex.Turn, error) {
	select {
	case <-controller.attachStarted:
	case <-ctx.Done():
	}
	return codex.Turn{}, errors.New("onboarding rejected")
}

func TestFailedOnboardingCancelsAndJoinsAttachmentWaiter(t *testing.T) {
	manager, state, _ := nativeManagerFixture(t)
	profile, err := json.Marshal(manager.config.Profiles["default"])
	if err != nil {
		t.Fatal(err)
	}
	commandID := "cmd_c123456789abcdefghjkmnpqrs"
	_, _, _, err = state.CreateSpawn(context.Background(), store.SpawnRequest{
		CommandID: commandID, InputDigest: testDigest("join-onboarding"), ProfileID: "default",
		AdapterID: codex.AdapterID, AdapterVersion: "fixture", SubjectNamespace: "codex", ProfileSnapshot: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(context.Background(), commandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(context.Background(), commandID, "codex", nativeThread); err != nil {
		t.Fatal(err)
	}
	evidence := &joiningAttachEvidence{fakeEvidence: &fakeEvidence{}, started: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{}), joined: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(evidence.release) }) }
	defer release()
	controller := &failedOnboardingController{fakeNativeController: &fakeNativeController{}, attachStarted: evidence.started}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := manager.onboard(ctx, controller, evidence, commandID, "native_identity_recorded", nativeThread, true)
		done <- err
	}()
	select {
	case <-evidence.cancelled:
	case <-ctx.Done():
		t.Fatal("attachment waiter was not cancelled")
	}
	select {
	case <-done:
		t.Fatal("onboarding returned before its attachment waiter exited")
	default:
	}
	release()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("missing onboarding error")
		}
	case <-ctx.Done():
		t.Fatal("onboarding failed to join its waiter")
	}
	select {
	case <-evidence.joined:
	default:
		t.Fatal("attachment waiter remains live")
	}
}
