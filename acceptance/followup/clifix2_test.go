//go:build acceptance && p6one

package followup

// CLIFIX2 A-1 to A-6 (spec implementation/2026-11-04-clifix2-cli-worker-fixes-
// contract-claude.md; B-1 to B-4). Scratch rooms with the fixture's fake host
// (wire values, add) or the real session-manager host with the fake Claude
// (the host's own range refusal, the reported auto-compact). The terminal UI is
// the built entry point run in a PTY. No model is called.
//
// Run: go test -tags 'acceptance p6one' -count=1 -run 'TestCF2' -v ./acceptance/followup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type cf2Out struct {
	buf bytes.Buffer
	ch  chan struct{}
}

// cf2TUIWorkers starts the terminal UI in the project folder and returns the
// header's `Workers:` value and the whole first screen.
func cf2TUIWorkers(t *testing.T, f *fixture) (count, screen string) {
	t.Helper()
	entry := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(entry); err != nil {
		f.goBuild(".", entry, "./cmd/teamup")
	}
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("fixture precondition: open PTY: %v", err)
	}
	master := os.NewFile(uintptr(masterFD), "/dev/ptmx")
	defer master.Close()
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	index, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", index), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(entry)
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "TERM=dumb")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatalf("fixture precondition: start the terminal UI: %v", err)
	}
	_ = slave.Close()
	out := &cf2Out{ch: make(chan struct{})}
	var lock = make(chan struct{}, 1)
	lock <- struct{}{}
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				<-lock
				out.buf.Write(chunk[:n])
				lock <- struct{}{}
			}
			if err != nil {
				close(out.ch)
				return
			}
		}
	}()
	snapshot := func() string {
		<-lock
		defer func() { lock <- struct{}{} }()
		return out.buf.String()
	}
	re := regexp.MustCompile(`Workers: (\S+)`)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if m := re.FindStringSubmatch(snapshot()); m != nil && m[1] != "unknown" {
			count = m[1]
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	screen = snapshot()
	_, _ = master.Write([]byte("q"))
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if count == "" {
		t.Fatalf("the terminal UI never showed a Workers count\n%s", screen)
	}
	return count, screen
}

// cf2WorkerDoc is one managed member in `worker list --json`.
type cf2WorkerDoc struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Membership string `json:"membership"`
	Name       string `json:"display_name"`
	Worker     *struct {
		State       string          `json:"state"`
		Autocompact json.RawMessage `json:"autocompact"`
	} `json:"worker"`
}

func cf2List(t *testing.T, f *fixture) []cf2WorkerDoc {
	t.Helper()
	out, errOut, code := f.run("worker", "list", "--json")
	if code != 0 {
		t.Fatalf("worker list --json exited %d\n%s\n%s", code, out, errOut)
	}
	var page struct {
		Members []cf2WorkerDoc `json:"members"`
	}
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		t.Fatalf("worker list --json: %v\n%s", err, out)
	}
	return page.Members
}

func cf2ByName(t *testing.T, f *fixture, name string) cf2WorkerDoc {
	t.Helper()
	for _, m := range cf2List(t, f) {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("worker list has no member named %s", name)
	return cf2WorkerDoc{}
}

// cf2Created is the answer of `worker create|add --json`.
func cf2Created(t *testing.T, out string) (member, command string) {
	t.Helper()
	var doc struct {
		MemberID string `json:"member_id"`
		Command  struct {
			CommandID string `json:"command_id"`
		} `json:"command"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || doc.MemberID == "" {
		t.Fatalf("worker create/add --json answer: %v\n%s", err, out)
	}
	return doc.MemberID, doc.Command.CommandID
}

// A-1 (B-1): a room with only the owner reads Workers: 0.
func TestCF2A1HeaderEmptyProject(t *testing.T) {
	r := newP6Room(t)
	if n := r.countAgents(); n != 0 {
		t.Fatalf("fixture precondition: %d agents in the new room, want 0", n)
	}
	count, screen := cf2TUIWorkers(t, r.f)
	if count != "0" {
		t.Errorf("A-1: header reads Workers: %s, want Workers: 0\n%s", count, screen)
	}
}

// A-2 (B-1): two agents read 2; after one is removed (dismissed) the header
// reads 1, and always equals the number of agent members worker list shows.
func TestCF2A2HeaderFollowsAgents(t *testing.T) {
	r := newP6Room(t)
	a := r.create("cf2-a")
	b := r.create("cf2-b")
	r.reportRunning(r.host, a.MemberID)
	r.reportRunning(r.host, b.MemberID)
	listed := func() int {
		n := 0
		for _, m := range cf2List(t, r.f) {
			if m.Kind == "agent" && m.Membership != "dismissed" {
				n++
			}
		}
		return n
	}
	count, screen := cf2TUIWorkers(t, r.f)
	if count != "2" || listed() != 2 {
		t.Errorf("A-2: two agents: header Workers: %s, worker list %d, want 2 and 2\n%s", count, listed(), screen)
	}
	var remove p6Command
	r.command(b.MemberID, "remove", map[string]any{"conversation": "keep"}).decode(t, &remove)
	if res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+remove.CommandID+":result", map[string]any{
		"outcome": "done", "text": "", "result": map[string]any{"type": "remove", "conversation": "kept"}}); res.Status != http.StatusNoContent {
		t.Fatalf("fixture precondition: remove result = %d %s", res.Status, res.Body)
	}
	count, screen = cf2TUIWorkers(t, r.f)
	if count != "1" || listed() != 1 {
		t.Errorf("A-2: one agent dismissed: header Workers: %s, worker list %d, want 1 and 1\n%s", count, listed(), screen)
	}
}

// A-3 and the create half of A-4 (B-2): the real host with the fake Claude.
// An omitted flag sends "auto"; 200000 sends the integer; once each runs the
// member's worker.autocompact is what was sent.
func TestCF2A3A4CreateAutocompact(t *testing.T) {
	h := newP6RealHost(t)
	create := func(name string, extra ...string) string {
		args := append([]string{"worker", "create", "--template", "claude-worker", "--folder", h.f.project,
			"--model", "sonnet", "--effort", "medium", "--name", name, "--json"}, extra...)
		out, errOut, code := h.f.run(args...)
		if code != 0 {
			t.Fatalf("%v exited %d\n%s\n%s", args, code, out, errOut)
		}
		member, _ := cf2Created(t, out)
		h.waitState(member, "running", 60*time.Second)
		return member
	}
	create("cf2-default")
	create("cf2-200k", "--autocompact", "200000")
	create("cf2-auto", "--autocompact", "auto")
	for name, want := range map[string]string{"cf2-default": `"auto"`, "cf2-200k": "200000", "cf2-auto": `"auto"`} {
		m := cf2ByName(t, h.f, name)
		if m.Worker == nil || strings.TrimSpace(string(m.Worker.Autocompact)) != want {
			t.Errorf("A-3/A-4: %s: worker.autocompact = %s, want %s", name, func() string {
				if m.Worker == nil {
					return "no worker"
				}
				return string(m.Worker.Autocompact)
			}(), want)
		}
	}
}

// The add half of A-4 (B-2) on the fixture's fake host: the command the host
// fetches carries args.autocompact "auto", and 150000 as a JSON integer.
func TestCF2A4AddAutocompact(t *testing.T) {
	r := newP6Room(t)
	const convA = "123e4567-e89b-12d3-a456-4266141740a1"
	const convB = "123e4567-e89b-12d3-a456-4266141740a2"
	r.host.report(convA, convB)
	wire := func(extra ...string) json.RawMessage {
		t.Helper()
		conv := map[bool]string{true: convA, false: convB}[len(extra) == 0]
		args := append([]string{"worker", "add", "--template", "claude-worker", "--adapter", "claude-stream-json",
			"--conversation", conv, "--name", "cf2-add-" + conv[len(conv)-1:], "--json"}, extra...)
		out, errOut, code := r.f.run(args...)
		if code != 0 {
			t.Fatalf("%v exited %d\n%s\n%s", args, code, out, errOut)
		}
		_, command := cf2Created(t, out)
		for _, c := range r.host.pending() {
			if c.CommandID == command {
				var a struct {
					Autocompact json.RawMessage `json:"autocompact"`
				}
				_ = json.Unmarshal(c.Args, &a)
				return a.Autocompact
			}
		}
		t.Fatalf("the host did not fetch command %s", command)
		return nil
	}
	if got := strings.TrimSpace(string(wire())); got != `"auto"` {
		t.Errorf("A-4: add without the flag sends args.autocompact %s, want \"auto\"", got)
	}
	if got := strings.TrimSpace(string(wire("--autocompact", "150000"))); got != "150000" {
		t.Errorf("A-4: add --autocompact 150000 sends args.autocompact %s, want the integer 150000", got)
	}
}

// A-5 (B-3), form half: a value that isn't auto or a whole number, a missing
// value and a repeated flag are usage errors (exit 2) and nothing is sent.
func TestCF2A5Usage(t *testing.T) {
	r := newP6Room(t)
	base := []string{"worker", "create", "--template", "claude-worker", "--folder", r.f.project, "--model", p6Model, "--effort", "medium", "--name", "cf2-usage"}
	for _, tc := range []struct {
		name  string
		extra []string
		want  string
	}{
		{"not a number", []string{"--autocompact", "lots"}, "--autocompact must be auto or a number of tokens"},
		{"zero", []string{"--autocompact", "0"}, "--autocompact must be auto or a number of tokens"},
		{"negative", []string{"--autocompact", "-5"}, "--autocompact must be auto or a number of tokens"},
		{"no value", []string{"--autocompact"}, "--autocompact requires one value"},
		{"twice", []string{"--autocompact", "auto", "--autocompact", "200000"}, "--autocompact was specified more than once"},
	} {
		agents := r.countAgents()
		out, errOut, code := r.f.run(append(append([]string{}, base...), tc.extra...)...)
		if code != 2 || !strings.Contains(out+errOut, tc.want) {
			t.Errorf("A-5 %s: want exit 2 with %q, got exit %d\n%s%s", tc.name, tc.want, code, out, errOut)
		}
		if n := r.countAgents(); n != agents {
			t.Errorf("A-5 %s: a usage error made a member (%d -> %d)", tc.name, agents, n)
		}
		if p := r.host.pending(); len(p) != 0 {
			t.Errorf("A-5 %s: a usage error sent a command: %d pending", tc.name, len(p))
		}
	}
}

// A-5 (B-3), range half: the number goes to the host. The command is admitted
// (exit 0, "Creating <name>…"); it then ends with the host's range text as its
// result, which `worker history` shows.
func TestCF2A5HostRangeRefusal(t *testing.T) {
	h := newP6RealHost(t)
	out, errOut, code := h.f.run("worker", "create", "--template", "claude-worker", "--folder", h.f.project,
		"--model", "sonnet", "--effort", "medium", "--autocompact", "50000", "--name", "cf2-range")
	if code != 0 || !strings.Contains(out+errOut, "Creating cf2-range") {
		t.Fatalf("A-5: --autocompact 50000: want exit 0 and Creating cf2-range…, got exit %d\n%s%s", code, out, errOut)
	}
	member := ""
	for _, m := range h.f.members(h.owner) {
		if m.Name == "cf2-range" {
			member = m.ID
		}
	}
	if member == "" {
		t.Fatalf("A-5: the admitted create made no member named cf2-range")
	}
	want := regexp.MustCompile(`create\s+refused\s+The auto-compact limit for .+ must be between 100000 and 1000000 tokens\.`)
	last := ""
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		o, e, c := h.f.run("worker", "history", member)
		last = fmt.Sprintf("exit %d stdout=%q stderr=%q", c, o, e)
		if want.MatchString(o) {
			return
		}
	}
	t.Errorf("A-5: worker history never showed the host's range refusal as the create's result; last: %s", last)
}

// A-6 (B-4): the two help lines, exactly.
func TestCF2A6Help(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		args []string
		line string
	}{
		{[]string{"help", "worker", "create"}, "teamup worker create [--host ID] --template ID --folder PATH --model MODEL [--effort LEVEL] [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]"},
		{[]string{"help", "worker", "add"}, "teamup worker add [--host ID] --template ID --adapter ID --conversation ID [--autocompact auto|TOKENS] --name NAME [--description TEXT] [--json]"},
	} {
		out, errOut, code := f.run(tc.args...)
		found := false
		for _, line := range strings.Split(out+errOut, "\n") {
			if strings.TrimSpace(line) == tc.line {
				found = true
			}
		}
		if code != 0 || !found {
			t.Errorf("A-6: teamup %s: want exit 0 and the line %q, got exit %d\n%s%s", strings.Join(tc.args, " "), tc.line, code, out, errOut)
		}
	}
}
