package codexadapter

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// The unauthorized frame is the one recorded 2026-11-19 from codex app-server
// after the refresh token was revoked.
const revokedMessage = "Your access token could not be refreshed because your refresh token was revoked. Please log out and sign in again."

func failedError(info string) string {
	if info == "" {
		return `{"message":"boom"}`
	}
	return `{"message":"` + revokedMessage + `","codexErrorInfo":` + info + `,"additionalDetails":null}`
}

// U-1: how Codex's turn outcomes are judged (TF-1).
func TestFailedTurnsAreJudgedByCodexErrorInfo(t *testing.T) {
	for _, c := range []struct {
		name, status, err string
		kind              adapter.EventKind
		failed            bool
		message           string
		class             adapter.Class
	}{
		{"unauthorized", "failed", failedError(`"unauthorized"`), adapter.Error, false, revokedMessage, adapter.AuthRequired},
		{"another error", "failed", failedError(`"serverOverloaded"`), adapter.Idle, true, revokedMessage, adapter.Recoverable},
		{"object error", "failed", failedError(`{"httpConnectionFailed":{"httpStatusCode":502}}`), adapter.Idle, true, revokedMessage, adapter.Recoverable},
		{"no error info", "failed", failedError(""), adapter.Idle, true, "boom", adapter.Recoverable},
		{"no error at all", "failed", "null", adapter.Idle, true, "no error text", adapter.Recoverable},
		{"completed", "completed", "null", adapter.Idle, false, "", adapter.Recoverable},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := startHarness(t, codex.RateLimitsRead{}, nil)
			if err := h.a.Land(context.Background(), "request-1", "mail"); err != nil {
				t.Fatal(err)
			}
			h.send("turn/started", startedParams())
			if got := h.next(); got.Kind != adapter.Busy {
				t.Fatalf("%+v", got)
			}
			h.send("turn/completed", completedParams(c.status, c.err))
			got := h.next()
			if got.Kind != c.kind || got.Failed != c.failed {
				t.Fatalf("%+v", got)
			}
			if c.message == "" && got.Err != nil || c.message != "" && (got.Err == nil || got.Err.Error() != c.message) {
				t.Fatalf("%+v", got)
			}
			if h.a.Classify(got.Err) != c.class && got.Err != nil {
				t.Fatalf("class %v", h.a.Classify(got.Err))
			}
		})
	}
}

// U-4: a failed setup turn fails Create and removes the thread (TF-4).
func TestCreateWithFailedSetupTurn(t *testing.T) {
	for _, c := range []struct {
		name, info, text string
		class            adapter.Class
	}{
		{"unauthorized", `"unauthorized"`, "Sign in to Codex on this machine, then press Start.", adapter.AuthRequired},
		{"other", `"serverOverloaded"`, "Codex didn't finish setting up the conversation.", adapter.Recoverable},
		{"none", "", "Codex didn't finish setting up the conversation.", adapter.Recoverable},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := fake()
			n.waitTurn = &codex.Turn{ID: turnID, Status: "failed", Error: json.RawMessage(failedError(c.info))}
			a := testAdapter(t, n)
			_, err := a.Create(context.Background(), "/folder", nil, "model", ptr("low"))
			if err == nil {
				t.Fatal("Create succeeded")
			}
			var text string
			if u, ok := err.(*adapter.UserActionError); ok {
				text = u.Text
			} else {
				text = err.Error()
			}
			if text != c.text || a.Classify(err) != c.class {
				t.Fatalf("%q %v", text, a.Classify(err))
			}
			if want := []string{"start", "turn", "wait", "delete", "close"}; !reflect.DeepEqual(n.calls, want) {
				t.Fatalf("%v want %v", n.calls, want)
			}
		})
	}
}

// U-5 (TF-6): a usage read refused for sign-in reaches the host as an Error
// classified auth_required, with no turn running.
func TestUsageReadSignInRefusalIsAnAuthError(t *testing.T) {
	n := &limitNative{notifyingNative: &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification)}}
	var options codex.LaunchOptions
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(_ context.Context, o codex.LaunchOptions) (Native, error) { options = o; return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(context.Background(), l.Subject) })
	<-events // the initial Idle
	if options.UsageUnauthorized == nil {
		t.Fatal("the usage hook is not set")
	}
	options.UsageUnauthorized(&codex.ControllerError{Kind: codex.ErrorRPC, Method: "account/rateLimits/read", Message: "failed to fetch codex rate limits: failed: 401 Unauthorized"})
	e := <-events
	if e.Kind != adapter.Error || a.Classify(e.Err) != adapter.AuthRequired || e.Err.Error() != "failed to fetch codex rate limits: failed: 401 Unauthorized" {
		t.Fatalf("%+v", e)
	}
}
