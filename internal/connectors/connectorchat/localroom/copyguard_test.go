package localroom

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"testing"
	"time"
)

func TestCopyguardDiscoveryRefusalStopsAttachment(t *testing.T) {
	for _, text := range []string{
		"Another copy of this room is running from /original. Stop it there with teamup server down before using this copy.",
		"This room's folder was moved from /original while its server ran. Stop it with teamup server down, then use it again.",
	} {
		t.Run(text, func(t *testing.T) {
			refusal := &localruntime.RootRefusalError{Message: text}
			attempts := 0
			discover := func(context.Context, string) (runtimecore.Status, error) {
				attempts++
				return runtimecore.Status{}, refusal
			}
			restore := ReplaceDiscoveryForTest(discover, discover)
			defer restore()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			room, err := New(ctx, testOptions())
			if room != nil {
				defer room.Close(context.Background())
			}
			if room != nil || err != refusal || attempts != 1 {
				t.Fatalf("New room=%v error=%v attempts=%d; want exact typed refusal after one attempt", room, err, attempts)
			}
			if attachmentFailureAction(refusal) != stopAttachment {
				t.Fatal("root refusal retries attachment")
			}
			r := testRoom(nil)
			defer r.Close(context.Background())
			err = r.attachmentFailure(refusal)
			if !errors.Is(err, errClosed) || !errors.Is(err, refusal) || err.Error() != text {
				t.Fatalf("fenced reconnect error=%v; want typed closed refusal with exact text", err)
			}
		})
	}
}
