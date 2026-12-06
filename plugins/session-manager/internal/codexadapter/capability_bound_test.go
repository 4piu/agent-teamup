package codexadapter

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"testing"
	"time"
)

type boundedNative struct {
	*fakeNative
	t *testing.T
}

func (n *boundedNative) ListModels(ctx context.Context) ([]codex.ModelOption, error) {
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > 15*time.Second {
		n.t.Errorf("capability native call has no 15-second bound: deadline=%v present=%v", d, ok)
	}
	return nil, nil
}
func TestCapabilityNativeCallsAreBounded(t *testing.T) {
	n := &boundedNative{fakeNative: fake(), t: t}
	n.pages = []codex.ThreadListPage{{}}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	if _, err := a.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type stalledNative struct {
	*fakeNative
	phase string
}

func (n *stalledNative) ListModels(ctx context.Context) ([]codex.ModelOption, error) {
	if n.phase == "models" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}
func (n *stalledNative) ListThreads(ctx context.Context, _ string, _ *string) (codex.ThreadListPage, error) {
	<-ctx.Done()
	return codex.ThreadListPage{}, ctx.Err()
}
func TestCapabilityExpiryClosesTemporaryNative(t *testing.T) {
	for _, phase := range []string{"models", "threads"} {
		t.Run(phase, func(t *testing.T) {
			n := &stalledNative{fakeNative: fake(), phase: phase}
			a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			_, err := a.Capabilities(ctx)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expiry: %v", err)
			}
			select {
			case <-n.Done():
			default:
				t.Fatal("temporary native left running")
			}
		})
	}
}
