//go:build acceptance

package at141

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The contract: dev-notes implementation/2026-10-22-wake-after-reconnect-contract-claude.md.
// Use case: the owner restarts the room; an idle agent conversation joined to
// it is sent a message; it is woken, as before the restart, with no one typing
// into its app.

const wakeWithin = 10 * time.Second

// sessionLease is how long the connector process is paused so the server
// expires its session and ends its event stream (a laptop asleep). The agent
// session lease is 90 s; AT141_PAUSE overrides it in seconds.
func sessionLease() time.Duration {
	if value, err := strconv.Atoi(os.Getenv("AT141_PAUSE")); err == nil && value > 0 {
		return time.Duration(value) * time.Second
	}
	return 100 * time.Second
}

// baseline proves the wiring before anything goes wrong: a message wakes the
// conversation, which reads and acknowledges it.
func baseline(t *testing.T, r *room, c *claude) {
	t.Helper()
	id := r.send(c.memberID, "AT-141 baseline", "normal")
	c.expectWake(wakeWithin, "baseline before any restart")
	c.readAndAcknowledge(id)
	c.drainWakes()
}

// T-1: restart the server, send an urgent message, the conversation is woken.
func TestT1UrgentWakeAfterRestart(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000001")
	baseline(t, r, c)
	r.restart()
	c.awaitConnected(30 * time.Second)
	id := r.send(c.memberID, "AT-141 T-1 urgent after restart", "urgent")
	c.expectWake(wakeWithin, "T-1 urgent message after a server restart")
	c.readAndAcknowledge(id)
}

// T-2a: the same for a normal message.
func TestT2NormalWakeAfterRestart(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000002")
	baseline(t, r, c)
	r.restart()
	c.awaitConnected(30 * time.Second)
	id := r.send(c.memberID, "AT-141 T-2 normal after restart", "normal")
	c.expectWake(wakeWithin, "T-2 normal message after a server restart")
	c.readAndAcknowledge(id)
}

// T-2b: a reconnect without a restart. The connector is paused past its
// session lease, so the server expires the session and drops its stream while
// the server keeps running. After it resumes and reconnects, a message wakes it.
func TestT2WakeAfterStreamDroppedWithoutRestart(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000003")
	baseline(t, r, c)
	serverBefore := r.serverPID()
	pause(t, c, sessionLease())
	if serverAfter := r.serverPID(); serverAfter != serverBefore {
		t.Fatalf("the server restarted (%s -> %s); this case needs it to stay up", serverBefore, serverAfter)
	}
	c.awaitConnected(30 * time.Second)
	c.drainWakes()
	id := r.send(c.memberID, "AT-141 T-2 after the stream was dropped", "normal")
	c.expectWake(wakeWithin, "T-2 message after the server dropped the stream, no restart")
	c.readAndAcknowledge(id)
}

// T-3: while the event stream can't open, the connector doesn't say it's
// connected; once it opens, a message sent meanwhile still wakes it. The room-
// wide limit of 64 live streams is filled by `chat watch` processes, so only
// the stream is refused; every other request works.
func TestT3NotConnectedWhileStreamCannotOpen(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000004")
	baseline(t, r, c)
	watchers := refuseStream(t, r, c)
	sentWhileRefused := r.send(c.memberID, "AT-141 T-3 sent while the stream can't open", "urgent")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok, status := c.connected(); ok {
			t.Fatalf("T-3: the connector says connected while its event stream can't open: %s", status)
		}
		time.Sleep(500 * time.Millisecond)
	}
	// Free one slot: the stream can open now.
	stop(watchers[len(watchers)-1])
	c.awaitConnected(30 * time.Second)
	c.expectWake(30*time.Second, "T-3 the message sent while the stream was refused, once it opens")
	c.readAndAcknowledge(sentWhileRefused)
}

// T-8 (AT-141 A2): opening or recovering the stream leaves the outstanding
// wake in place, and a wake that was pending is delivered exactly once. The
// recovery itself never reads or acknowledges for the agent.
func TestT8PendingWakeDeliveredOnceAfterRecovery(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000008")
	baseline(t, r, c)
	watchers := refuseStream(t, r, c)
	pending := r.send(c.memberID, "AT-141 T-8 pending while the stream can't open", "urgent")
	select {
	case wake := <-c.wakes:
		t.Fatalf("setup: a wake arrived while the stream was refused: %q", wake)
	case <-time.After(10 * time.Second):
	}
	if state := r.readState(pending, c.memberID); state != "unread" {
		t.Fatalf("T-8: before recovery the pending message is %q, want unread", state)
	}
	stop(watchers[len(watchers)-1])
	c.expectWake(30*time.Second, "T-8 the pending wake, once the stream opens")
	select {
	case wake := <-c.wakes:
		t.Fatalf("T-8: the pending wake was delivered twice; second: %q", wake)
	case <-time.After(5 * time.Second):
	}
	if state := r.readState(pending, c.memberID); state != "unread" {
		t.Fatalf("T-8: recovery changed the pending message to %q; only the agent may read or acknowledge it", state)
	}
	c.readAndAcknowledge(pending)
}

// refuseStream leaves the connector joined but unable to open its event
// stream: 63 watchers fill the room with the connector's own stream; the
// connector is paused past its session lease, so its stream ends and frees a
// slot; a 64th watcher takes that slot; the connector resumes. It returns the
// watchers; stopping the last one frees a slot again.
func refuseStream(t *testing.T, r *room, c *claude) []*exec.Cmd {
	t.Helper()
	watchers := startWatchers(t, r, 63)
	if refused := extraWatcherRefused(t, r); !refused {
		t.Fatal("setup: the room accepted a 65th stream; the limit isn't filled")
	}
	t.Logf("pausing the connector (pid %d) for %s", c.process.Process.Pid, sessionLease())
	if err := c.process.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(sessionLease())
	watchers = append(watchers, startWatchers(t, r, 1)...)
	if refused := extraWatcherRefused(t, r); !refused {
		t.Fatal("setup: the slot freed by the expired session wasn't refilled")
	}
	if err := c.process.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	return watchers
}

// pause stops the connector process for d, then resumes it.
func pause(t *testing.T, c *claude, d time.Duration) {
	t.Helper()
	t.Logf("pausing the connector (pid %d) for %s", c.process.Process.Pid, d)
	if err := c.process.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(d)
	if err := c.process.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
}

func startWatchers(t *testing.T, r *room, n int) []*exec.Cmd {
	t.Helper()
	var started []*exec.Cmd
	exited := make(chan string, n)
	for i := 0; i < n; i++ {
		log := filepath.Join(r.root, "watch-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".log")
		out, err := os.Create(log)
		if err != nil {
			t.Fatal(err)
		}
		command := r.command(r.path, nil, "chat", "watch", "--json")
		command.Stdout, command.Stderr = out, out
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { _ = command.Wait(); _ = out.Close(); exited <- log }()
		started = append(started, command)
		t.Cleanup(func() { stop(command) })
	}
	time.Sleep(3 * time.Second)
	// Each watcher must still hold its stream: a refused one exits at once.
	select {
	case log := <-exited:
		output, _ := os.ReadFile(log)
		t.Fatalf("setup: a watcher couldn't hold a stream: %s", strings.TrimSpace(string(output)))
	default:
	}
	return started
}

// extraWatcherRefused reports whether one more stream is refused at once.
func extraWatcherRefused(t *testing.T, r *room) bool {
	t.Helper()
	command := r.command(r.path, nil, "chat", "watch", "--json")
	var output strings.Builder
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		t.Logf("extra watcher ended: %v %s", err, strings.TrimSpace(output.String()))
		return err != nil
	case <-time.After(5 * time.Second):
		stop(command)
		<-done
		return false
	}
}

// stop kills a watcher; its own goroutine reaps it.
func stop(command *exec.Cmd) {
	if command.Process != nil {
		_ = command.Process.Kill()
	}
}

// T-1 (idle): the same restart, but the conversation stays idle afterwards: no
// tool call, so only the connector's own heartbeat and event pump reconnect it.
func TestT1UrgentWakeAfterRestartIdle(t *testing.T) {
	r := newRoom(t)
	c := r.joinClaude("41000000-0000-4000-8000-000000000005")
	baseline(t, r, c)
	r.restart()
	time.Sleep(20 * time.Second)
	id := r.send(c.memberID, "AT-141 T-1 urgent after restart, idle", "urgent")
	c.expectWake(wakeWithin, "T-1 urgent message after a server restart, conversation idle")
	c.readAndAcknowledge(id)
}
