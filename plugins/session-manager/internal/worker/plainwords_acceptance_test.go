//go:build acceptance

package worker

// This driver runs the committed host actor against a real scratch room. The
// adapter refuses Create and restoring the old app; the host owns the result.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type plainwordsRoom struct {
	client         *http.Client
	handle, output string
	result         teamup.WorkerCommandResult
}

func (r *plainwordsRoom) call(ctx context.Context, method, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://room"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "TeamupSession "+r.handle)
	req.Header.Set("Content-Type", "application/json")
	response, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != 204 {
		return fmt.Errorf("%s %s: %d %s", method, path, response.StatusCode, raw)
	}
	return nil
}
func (r *plainwordsRoom) PutWorkerReport(ctx context.Context, id string, body json.RawMessage) error {
	return r.call(ctx, "PUT", "/v1/hosts/self/workers/"+id, body)
}
func (r *plainwordsRoom) PostCommandResult(ctx context.Context, id string, result teamup.WorkerCommandResult) error {
	body, _ := json.Marshal(result)
	if err := r.call(ctx, "POST", "/v1/hosts/self/commands/"+id+":result", body); err != nil {
		return err
	}
	r.result = result
	return os.WriteFile(r.output, body, 0600)
}

type plainwordsApp struct {
	actorApp
	creates int
}

func (a *plainwordsApp) Create(context.Context, string, map[string]json.RawMessage, string, adapter.Effort) (adapter.Subject, error) {
	a.creates++
	return adapter.Subject{}, errors.New("native create refusal secret")
}
func TestPlainwordsHostClearRealRoom(t *testing.T) {
	root := os.Getenv("PLAINWORDS_HOST_ROOT")
	if root == "" {
		t.Skip("real-room driver requires explicit owned fixture inputs")
	}
	member, command := os.Getenv("PLAINWORDS_MEMBER"), os.Getenv("PLAINWORDS_COMMAND")
	if member == "" || command == "" {
		t.Fatal("missing real room command identity")
	}
	handle, err := os.ReadFile(filepath.Join(root, "host-state", "session_handle"))
	if err != nil {
		t.Fatal(err)
	}
	socket := "\x00teamup-v1-u" + fmt.Sprint(os.Getuid()) + "-" + os.Getenv("PLAINWORDS_ROOM")
	room := &plainwordsRoom{handle: string(handle), output: os.Getenv("PLAINWORDS_HOST_RESULT"), client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}}
	ctx := context.Background()
	store, err := OpenHostStore(ctx, filepath.Join(t.TempDir(), "host.sqlite3"), os.Getenv("PLAINWORDS_ROOM"), "plainwords-host-driver")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	w := sampleWorker()
	w.MemberID = member
	w.Folder = filepath.Join(root, "project")
	w.RunSwitch = "run"
	w.State = "running"
	w.SubState = stringPtr("idle")
	w.SubjectNamespace = stringPtr("claude-code-session-v1")
	w.SubjectValue = stringPtr("previous")
	w.Model = stringPtr("claude-sonnet-5-5")
	w.Effort = stringPtr("medium")
	if err = store.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	app := &plainwordsApp{}
	restores := 0
	actor, err := NewActor(ctx, store, member, app, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }, StartApp: func(context.Context, WorkerRecord) (string, error) {
		restores++
		return "", errors.New("native restore refusal secret")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	mustEvent(t, actor, ActorEvent{Connected: true})
	c := cmd(command, "clear")
	c.MemberID = member
	mustEvent(t, actor, ActorEvent{Command: &c})
	want := "Couldn't undo: restarting the previous conversation (Claude Code returned an error)."
	if room.result.Outcome != "failed" || strings.Count(room.result.Text, want) != 1 || restores != 3 || app.creates < 1 {
		t.Fatalf("result=%+v restores=%d creates=%d", room.result, restores, app.creates)
	}
	t.Logf("real-room host Clear: creates=%d restore attempts=%d outcome=%s text=%s", app.creates, restores, room.result.Outcome, room.result.Text)
}
