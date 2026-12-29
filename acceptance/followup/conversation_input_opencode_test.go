//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Typing into a managed OpenCode conversation through the real session manager
// host, the real OpenCode server behind the recording relay, and a loopback
// model provider. A typed command is answered by the relay (intercept-command),
// so no command runs and no model is called.
//
// Run: FU_BINARY=<core> FU_EXPECTED_SHA256=<sha> FU_SCRATCH=/tmp/tf \
//   go test -tags 'acceptance managedagents' -count=1 -timeout 30m -run '^TestConversationInputManagedOpenCode' -v ./acceptance/followup

func TestConversationInputManagedOpenCode(t *testing.T) {
	hostfixOCMu.Lock()
	hostfixOCBodies, hostfixOCBlock = nil, nil
	hostfixOCMu.Unlock()
	t.Cleanup(func() {
		hostfixOCMu.Lock()
		hostfixOCBlock = nil
		hostfixOCMu.Unlock()
	})
	r := hostfixOpenCodeRoom(t)
	if err := os.WriteFile(filepath.Join(r.wrapper, "intercept-command"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A project command the app lists by its file's own description.
	commands := filepath.Join(r.work, ".opencode", "command")
	if err := os.MkdirAll(commands, 0o700); err != nil {
		t.Fatal(err)
	}
	const probeText = "Probe command for typed input"
	if err := os.WriteFile(filepath.Join(commands, "typed-probe.md"), []byte("---\ndescription: "+probeText+"\n---\nReply exactly OK.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := r.create("typed-opencode")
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
	}, "OpenCode to list the project command")
	var sawInit bool
	for _, c := range list {
		if c.Turn != nil || c.Hint != "" || c.Description == "" {
			t.Errorf("OpenCode's /%s: description set, hint empty, turn null; got %+v", c.Name, c)
		}
		sawInit = sawInit || c.Name == "init"
		if c.Name == "typed-probe" && c.Description != probeText {
			t.Errorf("the project command carries its file's description %q, got %q", probeText, c.Description)
		}
	}
	if !sawInit {
		t.Errorf("OpenCode's own /init is listed: %+v", list)
	}

	// A listed command goes through the app's command route; an unlisted one is refused.
	if res := send("oc-command-1", "/typed-probe some args"); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"sent"`) {
		t.Fatalf("a listed command answers sent: %d %s", res.Status, res.Body)
	}
	var seen []gateRecord
	for _, rec := range gateRecords(r.wrapper) {
		if rec.str("event") == "typed_command" {
			seen = append(seen, rec)
		}
	}
	if len(seen) != 1 {
		t.Fatalf("the app's command route is called once, got %d: %v", len(seen), seen)
	}
	body, _ := json.Marshal(seen[0]["body"])
	var posted map[string]any
	_ = json.Unmarshal(body, &posted)
	if posted["name"] != "typed-probe" || posted["text"] != "some args" || posted["delivery"] != "queue" || len(posted) != 3 {
		t.Errorf("the command is posted as {name, text, delivery: queue}: %s", body)
	}
	ciRefusal(t, "an unlisted command", send("oc-command-2", "/nosuch"), http.StatusUnprocessableEntity, "worker_refused", "OpenCode doesn't run /nosuch from here.")
	if n := len(typedCommands(r.wrapper)); n != 1 {
		t.Errorf("a refused command reaches nothing: the command route was called %d times", n)
	}

	// Plain text is one user input, once per key.
	if res := send("oc-plain-1", "typed hello opencode"); res.Status != http.StatusOK || strings.ReplaceAll(string(res.Body), " ", "") != `{"outcome":"sent","reply":null}` {
		t.Fatalf("plain text answers sent: %d %s", res.Status, res.Body)
	}
	countModel := func(contains string) int {
		n := 0
		for _, b := range hostfixOCRequests() {
			if strings.Contains(b, contains) {
				n++
			}
		}
		return n
	}
	r.f.waitFor(60*time.Second, func() bool { return countModel("typed hello opencode") == 1 }, "the model to get the typed text")
	send("oc-plain-1", "typed hello opencode")
	r.waitIdle(m, 60*time.Second)
	if n := countModel("typed hello opencode"); n != 1 {
		t.Errorf("one key is one model request, got %d", n)
	}

	// A turn is open: text is refused and nothing reaches the app.
	var once sync.Once
	release := make(chan struct{})
	hostfixOCMu.Lock()
	hostfixOCBlock = func() {
		if countModel("keep going") > 0 {
			<-release
		}
	}
	hostfixOCMu.Unlock()
	defer once.Do(func() { close(release) })
	if res := send("oc-long-1", "keep going"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	r.f.waitFor(60*time.Second, func() bool { return countModel("keep going") == 1 }, "the long turn to reach the model")
	before := len(hostfixOCRequests())
	ciRefusal(t, "text while a turn runs", send("oc-busy-1", "typed while busy"), http.StatusUnprocessableEntity, "worker_refused", "OpenCode is busy.")
	time.Sleep(2 * time.Second)
	if after := len(hostfixOCRequests()); after != before || countModel("typed while busy") != 0 {
		t.Errorf("a refused send writes nothing to the app: %d model requests became %d", before, after)
	}
	once.Do(func() { close(release) })
}

func typedCommands(dir string) []gateRecord {
	var out []gateRecord
	for _, rec := range gateRecords(dir) {
		if rec.str("event") == "typed_command" {
			out = append(out, rec)
		}
	}
	return out
}
