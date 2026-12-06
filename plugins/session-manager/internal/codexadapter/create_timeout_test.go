package codexadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

type timeoutCloseNative struct {
	*fakeNative
	failure error
}

func (n *timeoutCloseNative) Close(ctx context.Context) error {
	err := n.fakeNative.Close(ctx)
	if n.failure != nil {
		err = n.failure
		n.failure = nil
	}
	return err
}
func TestCreateTimeoutUsesContractTextAcrossPhases(t *testing.T) {
	for _, phase := range []string{"launch", "start", "turn", "wait", "close"} {
		t.Run(phase, func(t *testing.T) {
			n := fake()
			failure := &codex.ControllerError{Kind: codex.ErrorTimeout, Method: phase, Message: "context deadline exceeded", Cause: context.DeadlineExceeded}
			a := testAdapter(t, n)
			switch phase {
			case "launch":
				a.Launch = func(context.Context, codex.LaunchOptions) (Native, error) { return nil, failure }
			case "start":
				n.startErr = failure
			case "turn":
				n.turnErr = failure
			case "wait":
				n.waitErr = failure
			case "close":
				a.Launch = func(context.Context, codex.LaunchOptions) (Native, error) {
					return &timeoutCloseNative{fakeNative: n, failure: failure}, nil
				}
			}
			_, err := a.Create(context.Background(), "/folder", nil, "model", nil)
			if err == nil || err.Error() != "Codex didn't finish setting up the conversation." || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s timeout: %v", phase, err)
			}
			if phase != "launch" {
				select {
				case <-n.Done():
				default:
					t.Fatal("temporary native left running")
				}
			}
			if phase == "turn" || phase == "wait" || phase == "close" {
				deleted := false
				for _, call := range n.calls {
					if call == "delete" {
						deleted = true
					}
				}
				if !deleted {
					t.Fatal("created thread cleanup not attempted", n.calls)
				}
			}
		})
	}
}
