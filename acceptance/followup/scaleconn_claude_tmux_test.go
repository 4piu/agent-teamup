//go:build acceptance

package followup

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// SCALECONN Claude Code under tmux (A-7, A-8; R-6, R-9). The app is the real
// Claude Code in a private tmux server with a local provider that answers no
// model call (newOwnClaude). A pass-through tmux on the connector's PATH logs
// every hand-over (load-buffer / paste-buffer / send-keys) with its time.
// The contract's two hours and five minutes are scaled (the 60 s receipt wait
// is a fixed bound): the turn is held 150 s and mail comes every 25 s.

var batchName = regexp.MustCompile(`teamup-([0-9a-z]{26})`)

// handOvers returns the time of every paste of each batch (paste-buffer is
// the moment the text reaches the input box).
func (c *ownClaude) handOvers() map[string][]time.Time {
	raw, _ := os.ReadFile(filepath.Join(c.f.root, "tmux-calls.log"))
	out := map[string][]time.Time{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != "load-buffer" {
			continue
		}
		m := batchName.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ns, err := time.ParseDuration(fields[0] + "ns")
		if err != nil {
			continue
		}
		out[m[1]] = append(out[m[1]], time.Unix(0, int64(ns)))
	}
	return out
}

func (c *ownClaude) pastes() int {
	raw, _ := os.ReadFile(filepath.Join(c.f.root, "tmux-calls.log"))
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[1] == "paste-buffer" {
			n++
		}
	}
	return n
}

func (c *ownClaude) pane(args ...string) {
	c.f.t.Helper()
	if out, err := exec.Command("tmux", append([]string{"-S", c.mux}, args...)...).CombinedOutput(); err != nil {
		c.f.t.Fatalf("tmux %v: %v %s", args, err, out)
	}
}

func (c *ownClaude) diagnosticHits() int {
	shown, errOut, _ := c.f.run("config", "show")
	text := shown + errOut + readLogs(filepath.Join(c.f.teamup(), "logs"))
	return len(regexp.MustCompile(`hasn't confirmed the last mail`).FindAllString(text, -1))
}

// A-7 (R-6, R-9): a long turn. Each batch is pasted exactly once and waits in
// Claude Code's input queue; after the turn every message reaches the
// conversation exactly once and no "hasn't confirmed" diagnostic shows.
func TestScaleconnA7ClaudeTmuxLongTurn(t *testing.T) {
	c := newOwnClaude(t, "tmux", "1000")
	f := c.f
	person, channel := f.sender(), f.channelID(c.operator)
	if err := os.WriteFile(filepath.Join(f.root, "hold-provider"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.pane("send-keys", "-t", "owned:0.0", "-l", "Start a long piece of work.")
	time.Sleep(250 * time.Millisecond)
	c.pane("send-keys", "-t", "owned:0.0", "Enter")
	f.waitFor(30*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(f.root, "provider-blocked"))
		return err == nil
	}, "setup: the turn is running (the provider holds its request)")
	var ids []string
	for i := 0; i < 5; i++ {
		ids = append(ids, f.post(person, channel, c.member, "scale-a7-"+string(rune('a'+i)), nil).ID)
		time.Sleep(25 * time.Second)
	}
	time.Sleep(25 * time.Second) // the turn has run 150 s
	during := c.handOvers()
	if err := os.Remove(filepath.Join(f.root, "hold-provider")); err != nil {
		t.Fatal(err)
	}
	// Up to 90 s for every message to be pasted. What reaches the conversation is
	// what was pasted: Claude Code's hook prompt repeats the whole input queue, so
	// the hook prompts are not counted.
	pasted := func() string {
		all := ""
		files, _ := filepath.Glob(filepath.Join(f.root, "paste-*.txt"))
		for _, name := range files {
			raw, _ := os.ReadFile(name)
			all += string(raw) + "\n"
		}
		return all
	}
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
		got, missing := pasted(), false
		for _, id := range ids {
			missing = missing || !strings.Contains(got, id)
		}
		if !missing {
			break
		}
	}
	time.Sleep(5 * time.Second)
	all := pasted()
	for _, id := range ids {
		if n := strings.Count(all, id); n != 1 {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: message %s was pasted into the conversation %d times, want exactly 1", id, n)
		}
	}
	if len(during) == 0 {
		t.Errorf("setup: no batch was pasted during the turn")
	}
	for name, at := range c.handOvers() {
		if len(at) != 1 {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: batch %s was pasted %d times, want exactly 1 (at %v)", name, len(at), at)
		}
	}
	if n := c.diagnosticHits(); n != 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d `hasn't confirmed` diagnostics while the session was busy, want none", n)
	}
}

// A-8 (R-6, R-9): idle session. The first paste is dropped; the second stays
// in the input box (no Enter) until the person presses Enter. Exactly two
// pastes, at least fetch_interval_ms apart; the diagnostic after the second
// wait; the hook after Enter accepts the batch and the mail isn't pasted again.
func TestScaleconnA8ClaudeTmuxDroppedAndUnsubmitted(t *testing.T) {
	c := newOwnClaude(t, "tmux", "1000")
	f := c.f
	person, channel := f.sender(), f.channelID(c.operator)
	shim := "#!/bin/sh\n" +
		"D=" + f.root + "\n" +
		"echo \"$(date +%s%N) $*\" >> $D/tmux-calls.log\n" +
		"case \"$1\" in\n" +
		" paste-buffer)\n  n=$(cat $D/pastes 2>/dev/null || echo 0); n=$((n+1)); echo $n > $D/pastes\n  [ $n -eq 1 ] && exit 0 ;;\n" +
		" send-keys)\n  n=$(cat $D/pastes 2>/dev/null || echo 0)\n  [ $n -le 2 ] && exit 0 ;;\n" +
		"esac\n" +
		"exec /usr/bin/tmux \"$@\"\n"
	if err := os.WriteFile(filepath.Join(f.root, "shim", "tmux"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	a := f.post(person, channel, c.member, "scale-a8-first", nil)
	posted := time.Now()
	f.waitFor(20*time.Second, func() bool { return c.pastes() >= 1 }, "setup: the first hand-over happens")
	time.Sleep(time.Until(posted.Add(150 * time.Second)))
	if n := c.pastes(); n != 2 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d pastes by 150 s after the mail, want exactly 2", n)
	}
	var times []time.Time
	for _, at := range c.handOvers() {
		times = append(times, at...)
	}
	if len(times) >= 2 {
		min, max := times[0], times[0]
		for _, at := range times {
			if at.Before(min) {
				min = at
			}
			if at.After(max) {
				max = at
			}
		}
		if len(times) == 2 && max.Sub(min) < 2*time.Second {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the two pastes came %s apart, want at least fetch_interval_ms (2 s)", max.Sub(min))
		}
	}
	if c.diagnosticHits() == 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: no `hasn't confirmed` diagnostic after the second wait")
	}
	c.operator = f.operator() // the first handle has gone idle for 150 s
	if c.seen(a.ID) {
		t.Fatal("setup: the batch was seen before the person pressed Enter")
	}
	c.pane("send-keys", "-t", "owned:0.0", "Enter")
	f.waitFor(30*time.Second, func() bool { return c.seen(a.ID) }, "SCALECONN_PRODUCT_FAILURE: the hook after Enter accepts the batch")
	time.Sleep(10 * time.Second)
	if n := c.pastes(); n != 2 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d pastes in all after Enter, want the mail not pasted again (2)", n)
	}
	got := 0
	for _, p := range c.prompts() {
		got += strings.Count(p.Prompt, a.ID)
	}
	if got != 1 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: the message reached the conversation %d times, want 1", got)
	}
}
