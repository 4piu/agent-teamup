//go:build acceptance && managedagents

package followup

import (
	"strconv"
	"syscall"
	"testing"
	"time"
)

// the owner's OpenCode on its free route (Gus's app) as
// a managed worker in a scratch room. Its managed connector is killed (SIGKILL
// to the exact PID, the app stays alive); the worker recovers on the same
// session and takes a message. One onboarding turn and one message turn, as in
// the OpenCode cases. Cleanup removes only sessions this run creates.
//
// Run: go test -tags 'acceptance managedagents' -count=1 -timeout 30m -v -run '^TestLinklostOpenCodeConnectorLost$' ./acceptance/followup
func TestLinklostOpenCodeConnectorLost(t *testing.T) {
	r := newManagedOpenCodeRoom(t)
	m, ses := r.createOC("ll-a7")
	pid, env := r.mcpChildOf(ses)
	if pid == "" {
		t.Fatalf("fixture precondition: the managed connector of opencode:%s runs", ses)
	}
	n, err := strconv.Atoi(pid)
	if err != nil {
		t.Fatalf("fixture precondition: connector pid %q", pid)
	}
	oldNonce := env["TEAMUP_MANAGED_NONCE"]
	killed := time.Now()
	if err := syscall.Kill(n, syscall.SIGKILL); err != nil {
		t.Fatalf("kill connector %d: %v", n, err)
	}
	var seenRecovering bool
	r.f.waitFor(20*time.Second, func() bool {
		state, sub, _ := r.worker(m)
		if state == "recovering" {
			seenRecovering = true
		}
		if !(seenRecovering && state == "running" && sub == "idle") {
			return false
		}
		_, e := r.mcpChildOf(ses)
		return e != nil && e["TEAMUP_MANAGED_NONCE"] != oldNonce
	}, "the worker recovering, then running and idle with a new connector and launch nonce within 20 s of the kill")
	t.Logf("recovered %s after the kill", time.Since(killed).Round(time.Millisecond))
	if got := r.session(m); got != ses {
		t.Errorf("the conversation is %s after recovery, want the same %s", got, ses)
	}
	r.ocTurn(m, ses, "(RECONNECT) Do nothing and end your turn.", "RECONNECT", false, 240*time.Second)
	r.waitIdle(m, 60*time.Second)
}
