//go:build acceptance && p62a

package followup

// SIGNEDOUT (AT-328, implementation/2026-11-19-signedout-codex-usage-read-
// contract-claude.md, case A-1; U-1 is the developer's). TURNFAIL's scratch room
// (newTFRoom) with the model-free fake Codex app answering every
// `account/rateLimits/read` with the recorded signed-out shape (JSON-RPC -32600
// `codex account authentication required to read rate limits`; the file
// `usage-signedout` beside the fake selects it). No mail is sent.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance p62a' -count=1 -timeout 20m -run '^TestSignedout' -v ./acceptance/followup

import (
	"net/http"
	"testing"
	"time"
)

// A-1 (SO-1): a managed Codex worker is started while Codex is signed out and no
// mail arrives; within 30 s of start it reads needs_you with the sign-in text.
func TestSignedoutA1WorkerNeedsYouWithoutMail(t *testing.T) {
	r := newTFRoom(t, tfTurns("complete", "complete"), false)
	touch(t, r.wrapper, "usage-signedout")
	model, effort := r.cheapModel()
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "create", "idempotency_key": "so-a1", "args": map[string]any{
		"host": r.hostID, "template": "codex-worker", "folder": r.work, "model": model, "effort": effort,
		"display_name": "so-a1", "description": "", "autocompact": "auto"}})
	if res.Status != http.StatusCreated {
		t.Fatalf("SIGNEDOUT_SETUP_FAILURE: create = %d %s, want 201", res.Status, res.Body)
	}
	var c struct {
		MemberID string `json:"member_id"`
	}
	res.decode(t, &c)
	r.f.t.Cleanup(func() { r.noteThread(c.MemberID) })
	r.f.waitFor(30*time.Second, func() bool { s, _, _ := r.worker(c.MemberID); return s == "needs_you" },
		"SO-1: the worker reads needs_you within 30 s of start, with no mail sent")
	if got := r.reasonOf(c.MemberID); got != tfSignIn {
		t.Errorf("SO-1: needs_you text = %q, want %q", got, tfSignIn)
	}
}
