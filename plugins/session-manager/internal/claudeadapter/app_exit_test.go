package claudeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// The Exited event carries how the process ended and what it wrote to its
// standard error, and the stream's own evidence still classifies the end.
func TestExitedEventCarriesTheAppExitAndStillClassifies(t *testing.T) {
	var opts claude.LaunchOptions
	project := t.TempDir()
	a := &Adapter{Project: adaptertest.Project(t, project), ConfigDir: t.TempDir(), Launch: func(_ context.Context, o claude.LaunchOptions) (Native, error) {
		opts = o
		return &fakeNative{done: make(chan struct{})}, nil
	}}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project, Template: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	opts.Observe("exited", &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "line one\n\nrefused as root\n", Err: ErrConversationUnavailable})
	select {
	case e := <-events:
		var exit *adapter.AppExitError
		if e.Kind != adapter.Exited || !errors.As(e.Err, &exit) {
			t.Fatalf("event = %+v", e)
		}
		if exit.Status != "exit status 1" || exit.Stderr != "line one | refused as root" {
			t.Fatalf("exit = %+v", exit)
		}
		if got := a.Classify(e.Err); got != adapter.ConversationUnavailable {
			t.Fatalf("class = %v, want ConversationUnavailable", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no Exited event")
	}
}
