//go:build acceptance

package p3storage

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A person who opens up their own project folder (a shared 0775 folder, then
// `chmod -R go+rX .teamup`) keeps a working room: restart, history, a new
// message, an agent's turn and `check` all work, with no refusal that talks
// about modes or owners. The agent here is the scripted connector the other
// cases use; it makes no model call.
func TestOpenedStateFolderKeepsWorking(t *testing.T) {
	f := newFixtureMode(t, 0o775)
	f.up()
	op := f.operator()
	channel := f.channelID(op)
	agentID := f.enroll("own-folder", "Own-folder agent")
	human := humanID(t, f, op)
	agent := f.connect("own-folder", "Own-folder agent", nil)
	if agent.Handle == "" {
		t.Fatalf("fixture precondition: agent connection refused: %d %s", agent.Result.Status, agent.Result.Body)
	}
	turn := func(handle string, text string) {
		t.Helper()
		stream := f.openLedger(handle, f.through(op))
		defer stream.stop()
		sent := f.post(f.sender(), channel, agentID, text, nil)
		f.waitFor(5*time.Second, func() bool { return sawAll(stream, []string{sent.ID}) == 1 }, "the agent receiving "+text)
		f.post(handle, channel, human, "reply to "+text, nil)
	}
	turn(agent.Handle, "before opening the folder")
	f.down()

	// Open the state folder up exactly as the person would.
	chmodRecursive(t, f.teamup())
	loosened := looseFiles(t, f.teamup())
	if len(loosened.files644) == 0 || loosened.dirs755 == 0 {
		t.Fatalf("fixture precondition: chmod -R go+rX left %d files at 0644 and %d folders at 0755", len(loosened.files644), loosened.dirs755)
	}
	if !loosened.has("room.sqlite3") || !loosened.hasSuffix(".json") {
		t.Fatalf("fixture precondition: the database and a config file must be among the 0644 files: %v", loosened.files644)
	}

	f.up()
	op = f.operator()
	if got := texts(f.messagesOf(op)); !strings.Contains(got, "before opening the folder") || !strings.Contains(got, "reply to before opening the folder") {
		t.Fatalf("history after the restart lost the earlier messages:\n%s", got)
	}
	agent = f.connect("own-folder", "Own-folder agent", nil)
	if agent.Handle == "" {
		t.Fatalf("the agent could not reconnect after the restart: %d %s", agent.Result.Status, agent.Result.Body)
	}
	turn(agent.Handle, "after opening the folder")
	if got := texts(f.messagesOf(op)); !strings.Contains(got, "reply to after opening the folder") {
		t.Fatalf("the agent's reply after the restart is missing:\n%s", got)
	}
	// The same read through the command line.
	if out, code := f.sendCLI(channel, agentID, "sent from the command line"); code != 0 {
		t.Fatalf("send after opening the folder exited %d: %s", code, out)
	}
	if out, errOut, code := f.run("history", "--json"); code != 0 || !strings.Contains(out, "sent from the command line") {
		t.Fatalf("history exited %d, stderr %q, stdout:\n%s", code, errOut, out)
	}
	if out, errOut, code := f.run("check"); code != 0 {
		t.Fatalf("check exited %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	} else {
		for _, word := range []string{"unsafe", "group-writable", "world-writable", "owned by"} {
			if strings.Contains(strings.ToLower(out+errOut), word) {
				t.Fatalf("check output mentions %q after the person opened their own folder:\n%s%s", word, out, errOut)
			}
		}
	}
	// Teamup left what the person set: nothing was tightened behind their back.
	after := looseFiles(t, f.teamup())
	if !after.has("room.sqlite3") {
		t.Fatalf("room.sqlite3 is no longer at 0644 after the restart; Teamup repaired a mode the person set: %v", after.files644)
	}
}

// What stays refused still is: a core that is not the build the project
// records, and the project file of another user.
func TestOpenedStateFolderStillRefusesWrongCore(t *testing.T) {
	f := newFixtureMode(t, 0o775)
	f.up()
	f.down()
	chmodRecursive(t, f.teamup())
	record := filepath.Join(f.teamup(), "toolchain.json")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	core, _ := doc["core"].(map[string]any)
	if core == nil {
		t.Fatalf("fixture precondition: toolchain.json has no core record:\n%s", data)
	}
	core["commit"] = "0000000000000000000000000000000000000000"
	core["version"] = "9.9.9"
	changed, _ := json.Marshal(doc)
	if err := os.WriteFile(record, changed, 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("start")
	if code == 0 {
		t.Fatalf("start accepted a core that is not the recorded build:\n%s%s", out, errOut)
	}
	t.Logf("start with a core that is not the recorded build exited %d: %s%s", code, out, errOut)
	if !strings.Contains(out+errOut, "core executable build identity does not match toolchain") {
		t.Fatalf("start was refused for another reason, or without saying why:\n%s%s", out, errOut)
	}
	refuseOwnerWords(t, "start", out+errOut)
	if f.socket() != "" {
		t.Fatal("a room is running although its core build was refused")
	}
	if err := os.WriteFile(record, data, 0o644); err != nil {
		t.Fatal(err)
	}
	f.up()
}

func refuseOwnerWords(t *testing.T, what, text string) {
	t.Helper()
	for _, word := range []string{"unsafe", "owner", "permission", "mode ", "group-writable", "world-writable"} {
		if strings.Contains(strings.ToLower(text), word) {
			t.Fatalf("%s output mentions %q, which a person who opened their own folder must not see:\n%s", what, word, text)
		}
	}
}

func chmodRecursive(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode().Perm()
		if mode&0o400 != 0 { // go+r
			mode |= 0o044
		}
		if d.IsDir() || mode&0o100 != 0 { // go+X
			mode |= 0o011
		}
		return os.Chmod(path, mode)
	})
	if err != nil {
		t.Fatal(err)
	}
}

type looseness struct {
	files644 []string
	dirs755  int
}

func (l looseness) has(base string) bool {
	for _, p := range l.files644 {
		if filepath.Base(p) == base {
			return true
		}
	}
	return false
}

func (l looseness) hasSuffix(suffix string) bool {
	for _, p := range l.files644 {
		if strings.HasSuffix(p, suffix) {
			return true
		}
	}
	return false
}

func looseFiles(t *testing.T, root string) looseness {
	t.Helper()
	var out looseness
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir() && info.Mode().Perm() == 0o755:
			out.dirs755++
		case info.Mode().IsRegular() && info.Mode().Perm() == 0o644:
			out.files644 = append(out.files644, path)
		}
		return nil
	})
	return out
}

func humanID(t *testing.T, f *fixture, handle string) string {
	t.Helper()
	for _, m := range f.members(handle) {
		if m.Kind == "human" {
			return m.ID
		}
	}
	t.Fatal("room has no human member")
	return ""
}

func texts(messages []listedMessage) string {
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(m.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

func (f *fixture) messagesOf(handle string) []listedMessage {
	f.t.Helper()
	messages, _, _ := f.listMessages(handle, 100)
	return messages
}

// The project file of another user is still refused. A user namespace makes
// that safe to set up: inside it, a root-owned file bound over project.json
// belongs to another account, and nothing outside the namespace changes.
func TestOpenedStateFolderStillRefusesProjectFileOfAnotherUser(t *testing.T) {
	if err := exec.Command("unshare", "-Urm", "true").Run(); err != nil {
		t.Skipf("user namespaces are not available here: %v", err)
	}
	f := newFixtureMode(t, 0o775)
	chmodRecursive(t, f.teamup())
	script := `set -e
test "$(stat -c %u "$1")" = 0
mount --bind /etc/hostname "$1"
test "$(stat -c %u "$1")" != 0
exec "$2" start`
	cmd := exec.Command("unshare", "-Urm", "--map-root-user", "bash", "-c", script, "bash", filepath.Join(f.teamup(), "project.json"), f.executable())
	cmd.Dir, cmd.Env = f.project, f.env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err == nil {
		t.Fatalf("start accepted a project file that belongs to another account:\n%s", out.String())
	}
	t.Logf("start with another account's project file: %v: %s", err, out.String())
	if !strings.Contains(out.String(), "belongs to another account") {
		t.Fatalf("start was refused for another reason, or without saying why:\n%s", out.String())
	}
	refuseOwnerWords(t, "start", strings.ReplaceAll(out.String(), "belongs to another account", ""))
}
