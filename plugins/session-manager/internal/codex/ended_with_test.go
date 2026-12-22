package codex

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// A process exit that is already recorded is always the answer, not a coin
// toss against the wait for an exit that is coming.
func TestEndedWithPrefersARecordedExit(t *testing.T) {
	c := &Controller{cmd: &nativeprocess.Command{}, done: make(chan struct{}), exit: &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "refused as root"}}
	close(c.done)
	cause := errors.New("call failed")
	for i := 0; i < 500; i++ {
		err := c.EndedWith(context.Background(), cause)
		var exit *nativeprocess.ProcessExit
		if !errors.As(err, &exit) || exit.Stderr != "refused as root" || !errors.Is(err, cause) {
			t.Fatalf("EndedWith = %v, want the recorded exit with the call error as its cause", err)
		}
	}
}
