package manager

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestReviewB4SuccessfulEffectIsNeverRepeatedWithoutProof(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, s, "cmd_review_success")
	runtime.proves = []bool{false, true}
	removeConversation(t, m, "cmd_0123456789abcdefghjkmnpq11", b, "delete")
	_ = m.RunRemovalPass(ctx)
	if err := m.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if runtime.calls != 1 {
		t.Fatalf("successful effect repeated before positive observation: effects=%d observations=%d", runtime.calls, runtime.observes)
	}
}

type reviewHookRuntime struct {
	*fakeDisposer
	hook func(DispositionConnection) DispositionConnection
}

func (r *reviewHookRuntime) ConnectDisposition(ctx context.Context, p config.Profile, scope, location string) (DispositionConnection, error) {
	c, err := r.fakeDisposer.ConnectDisposition(ctx, p, scope, location)
	if c != nil {
		c = r.hook(c)
	}
	return c, err
}

func TestReviewB4D9DuringConnectionAdmissionPreventsNewEffect(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, s, "cmd_review_d9")
	const control = "ctl_0123456789abcdefghjkmnpq12"
	m.runtime = &reviewHookRuntime{fakeDisposer: runtime, hook: func(c DispositionConnection) DispositionConnection {
		links, err := s.ObligationLinks(ctx, control, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, link := range links {
			if link.Kind == store.ResourceNativeSession {
				if err := s.CloseUnresolved(ctx, control, 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
					t.Fatal(err)
				}
			}
		}
		return c
	}}
	removeConversation(t, m, "cmd_0123456789abcdefghjkmnpq12", b, "delete")
	_ = m.RunRemovalPass(ctx)
	if runtime.calls != 0 {
		t.Fatalf("new destructive effect sent after D9 closed its link: %d", runtime.calls)
	}
}

type reviewCaptureConnection struct {
	DispositionConnection
	t *testing.T
	s *store.Store
}

func (c *reviewCaptureConnection) Effect(ctx context.Context, action, locator string) error {
	attempts, err := c.s.OpenInspections(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(attempts) != 1 || len(attempts[0].ProcessEvidence) == 0 {
		c.t.Errorf("destructive RPC entered before exact cleanup process identity persisted: %+v", attempts)
	}
	return ErrDispositionNotPerformed
}
func TestReviewB4ProcessIdentityPersistsBeforeDestructiveRPC(t *testing.T) {
	ctx := context.Background()
	m, s, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, s, "cmd_review_capture")
	m.runtime = &reviewHookRuntime{fakeDisposer: runtime, hook: func(c DispositionConnection) DispositionConnection { return &reviewCaptureConnection{c, t, s} }}
	removeConversation(t, m, "cmd_0123456789abcdefghjkmnpq13", b, "delete")
	_ = m.RunRemovalPass(ctx)
}
