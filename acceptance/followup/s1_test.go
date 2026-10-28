//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// FUC-2b: two members send 200 each at the same time; none is refused (F2).
func TestFUC2bTwoMembersAtOnce(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	target := f.enroll("fuc2b-target", "FUC2b Target")
	f.enroll("fuc2b-agent", "FUC2b Agent")
	agent := f.connect("fuc2b-agent", "FUC2b Agent", nil)
	if agent.Handle == "" {
		t.Fatalf("fixture precondition: agent connection refused: %d %s", agent.Result.Status, agent.Result.Body)
	}
	person := f.sender()
	channel := f.channelID(op)
	var wg sync.WaitGroup
	failures := make(chan string, 400)
	start := time.Now()
	for who, handle := range map[string]string{"person": person, "agent": agent.Handle} {
		for i := 0; i < 200; i++ {
			wg.Add(1)
			go func(who, handle string, i int) {
				defer wg.Done()
				_, status, _, raw, err := f.postAttempt(handle, channel, target, fmt.Sprintf("fuc2b-%s-%03d", who, i), nil, "")
				if err != nil {
					failures <- who + ": " + err.Error()
				} else if status != http.StatusCreated {
					failures <- fmt.Sprintf("%s %d: %d %s", who, i, status, raw)
				}
			}(who, handle, i)
		}
	}
	wg.Wait()
	close(failures)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("PRECONDITION NOT MET: 400 sends took %s; the case needs the rate inside 5 s", elapsed)
	}
	for msg := range failures {
		t.Fatalf("a send was refused: %s", msg)
	}
}

// FUC-7b: a database-location key in the host's plugin section is refused as
// unknown (F8, A13 D1), at reload with nothing applied, and at start with the
// room up and the key named (A9).
func TestFUC7bStatePathKeyIsRefused(t *testing.T) {
	s4Only(t) // A20: the plugin-section arm is an S4 case
	f := newFixture(t)
	f.installSessionManager()
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	path := filepath.Join(f.teamup(), "config", "plugins", sessionManagerID+".json")
	// The section file exists only when the bundle ships defaults; the real
	// session manager does not, so the operator creates it (docs/plugins.md).
	original, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			t.Fatalf("fixture precondition: read the host's plugin section: %v", err)
		}
		original = []byte("{}\n")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var section map[string]any
	if err := json.Unmarshal(original, &section); err != nil {
		t.Fatalf("fixture precondition: the host's plugin section is not an object: %v", err)
	}
	section["state_path"] = filepath.Join(f.root, "elsewhere.sqlite3")
	editedBytes, err := json.MarshalIndent(section, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	edited := string(editedBytes) + "\n"
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("config", "reload")
	text := out + errOut
	if code == 0 || !strings.Contains(text, "Nothing applied.") || !strings.Contains(text, "state_path") {
		t.Fatalf("reload: want a non-zero exit, `Nothing applied.` and a line naming state_path; got exit %d:\n%s", code, text)
	}
	if got, _ := os.ReadFile(path); string(got) != edited {
		t.Fatal("the refused file was changed by the room")
	}
	// At start: a defect confined to one key warns and the room starts (A9).
	f.down()
	f.up()
	if f.socket() == "" {
		t.Fatal("the room did not start with a state_path key in the host's section")
	}
	show, showErr, _ := f.run("config", "show")
	if !strings.Contains(show+showErr, "state_path") {
		logs := readLogs(filepath.Join(f.teamup(), "logs"))
		if !strings.Contains(logs, "state_path") {
			t.Fatalf("neither `config show` nor the logs name state_path after start:\n%s%s", show, showErr)
		}
	}
	// The location did not move: the host's store is still under data/plugins/<id>.
	if _, err := os.Stat(filepath.Join(f.root, "elsewhere.sqlite3")); err == nil {
		t.Fatal("the host created a database at the refused location")
	}
}
