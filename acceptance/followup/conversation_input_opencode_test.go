//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Typing into a managed OpenCode conversation through the real session manager
// host and the real OpenCode server behind the recording relay, which records every
// write and can withhold a turn's end (hold-succeeded). The commands run for real
// against the loopback model stub.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 30m -run '^TestConversationInputManagedOpenCode' -v ./acceptance/followup

func TestConversationInputManagedOpenCode(t *testing.T) {
	r := hostfixOpenCodeRoom(t)
	// A command of the user's own config the app lists by its file's description:
	// the host starts the app without its project config.
	config := ""
	for _, kv := range r.f.env {
		if v, ok := strings.CutPrefix(kv, "XDG_CONFIG_HOME="); ok {
			config = v
		}
	}
	if config == "" {
		t.Fatalf("fixture precondition: the fixture's XDG_CONFIG_HOME")
	}
	commands := filepath.Join(config, "opencode", "command")
	if err := os.MkdirAll(commands, 0o700); err != nil {
		t.Fatal(err)
	}
	const probeText = "Probe command for typed input"
	if err := os.WriteFile(filepath.Join(commands, "typed-probe.md"), []byte("---\ndescription: "+probeText+"\n---\nReply exactly OK.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := r.create("typed-opencode")
	// The app's session of this worker, from the host's own log line.
	session := ""
	r.f.waitFor(20*time.Second, func() bool {
		if hit := regexp.MustCompile(`worker ` + m + `: created conversation opencode:(ses_[A-Za-z0-9]+)`).FindStringSubmatch(r.hostLog()); hit != nil {
			session = hit[1]
		}
		return session != ""
	}, "the host's log of the worker's session")
	promptPath, commandPath := "/api/session/"+session+"/prompt", "/api/session/"+session+"/command"
	writes := func(path string) []map[string]any {
		var out []map[string]any
		for _, rec := range gateRecords(r.wrapper) {
			if rec.str("event") != "request" || rec.str("path") != path {
				continue
			}
			var body map[string]any
			if json.Unmarshal([]byte(rec.str("body")), &body) == nil {
				out = append(out, body)
			}
		}
		return out
	}
	allWrites := func() int {
		n := 0
		for _, rec := range gateRecords(r.wrapper) {
			if rec.str("event") == "request" {
				n++
			}
		}
		return n
	}
	send := func(key, text string) apiResult {
		t.Helper()
		got := ciCall(r.f, r.owner, http.MethodPost, ciSendPath(m), key, map[string]any{"text": text})
		if got.err != nil {
			t.Fatalf("send %q: %v", text, got.err)
		}
		return got.res
	}

	// The list is the running server's own: the app starts with an empty list,
	// so it is read until the project command is loaded.
	type command struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Hint        string `json:"hint"`
		Turn        *bool  `json:"turn"`
	}
	var list []command
	r.f.waitFor(60*time.Second, func() bool {
		res := ciCall(r.f, r.owner, http.MethodGet, ciCommandsPath(m), "", nil)
		if res.err != nil || res.res.Status != http.StatusOK {
			t.Fatalf("app-commands: %d %s %v", res.res.Status, res.res.Body, res.err)
		}
		var doc struct {
			Commands []command `json:"commands"`
		}
		res.res.decode(t, &doc)
		list = doc.Commands
		for _, c := range list {
			if c.Name == "typed-probe" {
				return true
			}
		}
		return false
	}, "OpenCode to list the configured command")
	var sawInit bool
	for _, c := range list {
		if c.Turn != nil || c.Hint != "" || c.Description == "" {
			t.Errorf("OpenCode's /%s: description set, hint empty, turn null; got %+v", c.Name, c)
		}
		sawInit = sawInit || c.Name == "init"
		if c.Name == "typed-probe" && c.Description != probeText {
			t.Errorf("the configured command carries its file's description %q, got %q", probeText, c.Description)
		}
	}
	if !sawInit {
		t.Errorf("OpenCode's own /init is listed: %+v", list)
	}

	ended := func() int {
		n := 0
		for _, rec := range gateRecords(r.wrapper) {
			if rec.str("event") == "sse_frame" && strings.Contains(rec.str("frame"), "session.execution.succeeded") && strings.Contains(rec.str("frame"), `"sessionID":"`+session+`"`) {
				n++
			}
		}
		return n
	}
	// A listed command goes through the app's command route and runs to its end.
	if res := send("oc-command-1", "/typed-probe some args"); res.Status != http.StatusOK || !ciOutcomeIs(string(res.Body), "sent") {
		t.Fatalf("a listed command answers sent: %d %s", res.Status, res.Body)
	}
	posted := writes(commandPath)
	if len(posted) != 1 || len(posted[0]) != 3 || posted[0]["name"] != "typed-probe" || posted[0]["text"] != "some args" || posted[0]["delivery"] != "queue" {
		t.Errorf("one write to %s, exactly {name, text, delivery: queue}: %v", commandPath, posted)
	}
	r.f.waitFor(60*time.Second, func() bool { return ended() == 1 }, "the command's turn to end")
	r.waitIdle(m, 60*time.Second)

	// An unlisted command is refused and reaches nothing.
	before := allWrites()
	ciRefusal(t, "an unlisted command", send("oc-command-2", "/nosuch"), http.StatusUnprocessableEntity, "worker_refused", "OpenCode doesn't run /nosuch from here.")
	time.Sleep(time.Second)
	if after := allWrites(); after != before {
		t.Errorf("a refused command writes nothing to the app: %d writes became %d", before, after)
	}

	// Plain text is one prompt to this worker's session, with exactly the typed text, once per key.
	plainRes := send("oc-plain-1", "typed hello opencode")
	if plainRes.Status != http.StatusOK || !ciJSONEqual(string(plainRes.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %d %s", plainRes.Status, plainRes.Body)
	}
	r.f.waitFor(30*time.Second, func() bool { return len(writes(promptPath)) == 1 }, "the app to get the typed text")
	beforeReplay := allWrites()
	if replay := send("oc-plain-1", "typed hello opencode"); replay.Status != plainRes.Status || !ciJSONEqual(string(replay.Body), string(plainRes.Body)) {
		t.Errorf("the replay answers the same: %d %s vs %d %s", replay.Status, replay.Body, plainRes.Status, plainRes.Body)
	}
	time.Sleep(time.Second)
	if afterReplay := allWrites(); afterReplay != beforeReplay {
		t.Errorf("a replay writes nothing to the app: %d writes became %d", beforeReplay, afterReplay)
	}
	r.f.waitFor(30*time.Second, func() bool { return ended() == 2 }, "the typed text's turn to end")
	r.waitIdle(m, 60*time.Second)
	if prompts := writes(promptPath); len(prompts) != 1 || prompts[0]["text"] != "typed hello opencode" {
		t.Errorf("one key is one write to %s carrying exactly the typed text: %v", promptPath, prompts)
	}

	// A turn is open (its end is withheld): text is refused and nothing reaches the app.
	if err := os.WriteFile(filepath.Join(r.wrapper, "hold-succeeded"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := send("oc-long-1", "keep going"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	r.f.waitFor(30*time.Second, func() bool { return len(writes(promptPath)) == 2 }, "the long turn's prompt")
	before = allWrites()
	ciRefusal(t, "text while a turn runs", send("oc-busy-1", "typed while busy"), http.StatusUnprocessableEntity, "worker_refused", "OpenCode is busy.")
	time.Sleep(time.Second)
	if after := allWrites(); after != before {
		t.Errorf("a refused send writes nothing to the app: %d writes became %d", before, after)
	}
	if prompts := writes(promptPath); len(prompts) != 2 || prompts[1]["text"] != "keep going" {
		t.Errorf("the session's prompts are the typed text and the long turn's: %v", prompts)
	}
	_ = os.Remove(filepath.Join(r.wrapper, "hold-succeeded"))
	r.waitIdle(m, 60*time.Second)
}
