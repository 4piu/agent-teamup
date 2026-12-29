//go:build acceptance && managedagents

package followup

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Typing into a managed Copilot conversation through the real session manager
// host, with the model-free ACP fake in place of Copilot. The fake answers a
// local command only as streamed message chunks before the prompt ends, as the
// recorded app does, and keeps a (CT-LONG) turn open until a release file appears.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 30m -run '^TestConversationInputManagedCopilot' -v ./acceptance/followup

func TestConversationInputManagedCopilot(t *testing.T) {
	r, m, id := newCopilotFakeRoom(t, "typed-copilot")
	send := func(key, text string) (apiResult, time.Duration) {
		t.Helper()
		begin := time.Now()
		got := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), key, map[string]any{"text": text})
		if got.err != nil {
			t.Fatalf("send %q: %v", text, got.err)
		}
		return got.res, time.Since(begin)
	}

	// The list is the app's latest available_commands_update, with each hint.
	res := ciCall(r.f, r.owner, http.MethodGet, ciCommandsPath(m), "", nil)
	if res.err != nil {
		t.Fatal(res.err)
	}
	var list struct {
		Commands []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Hint        string `json:"hint"`
			Turn        *bool  `json:"turn"`
		} `json:"commands"`
	}
	res.res.decode(t, &list)
	var got []string
	for _, c := range list.Commands {
		got = append(got, c.Name+"|"+c.Description+"|"+c.Hint)
		if c.Turn != nil {
			t.Errorf("Copilot gives no turn flag for /%s: %v", c.Name, *c.Turn)
		}
	}
	want := "session|Show information about the current session|,usage|Show session usage|[detail],slow|A local command that takes a while|"
	if res.res.Status != http.StatusOK || strings.Join(got, ",") != want {
		t.Fatalf("Copilot's commands in its order: want %s, got %d %s", want, res.res.Status, res.res.Body)
	}

	// A local command answers done with its streamed text, joined in order.
	res2, took := send("cp-session-1", "/session")
	var done struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	res2.decode(t, &done)
	if res2.Status != http.StatusOK || done.Outcome != "done" || done.Reply == nil || *done.Reply != "Session Info\n\nID: "+id {
		t.Errorf("/session answers done with the joined chunks: %d %s", res2.Status, res2.Body)
	}
	if took > 5*time.Second {
		t.Errorf("a quick local command answers within the wait, took %s", took)
	}
	// The next send follows the answer at once: the worker takes input again as soon as `done` returns.
	// A command still running after 5 s answers sent; the reply then arrives in the conversation.
	slow, took := send("cp-slow-1", "/slow")
	if slow.Status != http.StatusOK || !ciOutcomeIs(string(slow.Body), "sent") {
		t.Errorf("a command still running after 5 s answers sent: %d %s", slow.Status, slow.Body)
	}
	if took < 4*time.Second || took > 9*time.Second {
		t.Errorf("the send waits about 5 s for the command's own end, took %s", took)
	}
	r.waitPrompt(id, "/slow", true, 30*time.Second)
	r.waitIdle(m, 30*time.Second)
	// Once per key: the same key answers the same, and the app saw one prompt.
	if again, _ := send("cp-session-1", "/session"); string(again.Body) != string(res2.Body) {
		t.Errorf("the replay answers the same body: %s vs %s", again.Body, res2.Body)
	}
	if n := len(r.promptWith(id, "/session")); n != 1 {
		t.Errorf("one key is one prompt, the app saw %d", n)
	}

	// Plain text never waits: it is one prompt.
	plain, took := send("cp-plain-1", "typed hello copilot")
	if plain.Status != http.StatusOK || !ciJSONEqual(string(plain.Body), `{"outcome":"sent","reply":null}`) || took > 4*time.Second {
		t.Fatalf("plain text answers sent at once: %d %s after %s", plain.Status, plain.Body, took)
	}
	if prompts := r.waitPrompt(id, "typed hello copilot", true, 60*time.Second); len(prompts) != 1 {
		t.Errorf("plain text is one prompt, the app saw %d", len(prompts))
	}
	r.waitIdle(m, 30*time.Second)

	// A turn is open: any send is refused and nothing reaches the app.
	if res, _ := send("cp-long-1", "(CT-LONG) keep going"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	r.waitPrompt(id, "(CT-LONG)", false, 30*time.Second)
	before := len(r.prompts())
	busyText, _ := send("cp-busy-1", "typed while busy")
	ciRefusal(t, "text while a turn runs", busyText, http.StatusUnprocessableEntity, "worker_refused", "Copilot is busy.")
	busyCommand, _ := send("cp-busy-2", "/session")
	ciRefusal(t, "a command while a turn runs", busyCommand, http.StatusUnprocessableEntity, "worker_refused", "Copilot is busy.")
	if after := len(r.prompts()); after != before {
		t.Errorf("a refused send writes nothing to the app: %d prompts became %d", before, after)
	}
	if err := os.WriteFile(filepath.Join(r.wrapDir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.waitIdle(m, 30*time.Second)
}

// A command whose turn log can't be read still answers inside the host's 8 s
// budget, and the next send right after the answer is taken, not refused as busy.
func TestConversationInputManagedCopilotUnreadableLog(t *testing.T) {
	r, m, id := newCopilotFakeRoom(t, "typed-copilot-log")
	// The command's turn ends 4 s in; its log is a pipe that blocks every read.
	if err := os.WriteFile(filepath.Join(r.wrapDir, "stall-log"), []byte("4s"), 0o600); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	got := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), "cp-usage-stall", map[string]any{"text": "/usage"})
	if got.err != nil {
		t.Fatal(got.err)
	}
	took := time.Since(begin)
	var done struct {
		Outcome string  `json:"outcome"`
		Reply   *string `json:"reply"`
	}
	got.res.decode(t, &done)
	if got.res.Status != http.StatusOK || done.Outcome != "done" || done.Reply == nil || *done.Reply != "Usage Info\n\nID: "+id {
		t.Fatalf("the command answers done with its reply although its log can't be read: %d %s after %s", got.res.Status, got.res.Body, took)
	}
	if took > 7500*time.Millisecond {
		t.Errorf("the reply leaves room inside the host's 8 s budget, took %s", took)
	}
	// Directly after done: no wait, no idle poll.
	next := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), "cp-after-stall", map[string]any{"text": "typed after an unreadable log"})
	if next.err != nil {
		t.Fatal(next.err)
	}
	if next.res.Status != http.StatusOK || !ciJSONEqual(string(next.res.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("the next send is taken at once: %d %s", next.res.Status, next.res.Body)
	}
	if prompts := r.waitPrompt(id, "typed after an unreadable log", true, 60*time.Second); len(prompts) != 1 {
		t.Errorf("the next send is one prompt, the app saw %d", len(prompts))
	}
	r.waitIdle(m, 30*time.Second)
}
