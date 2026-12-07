package codex

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// The limit applies to the connector process, including replacement rooms.
var ownQueueIdleDiagnosticOnce sync.Once

const (
	queueCommandTimeout = 30 * time.Second
	queueOutputCapacity = 64 << 10
	// Linux MAX_ARG_STRLEN includes the terminating NUL byte.
	ownQueueCapacity = 131071
)

// Keep the first bounded output from each pipe while draining every byte, so
// a noisy child neither grows connector memory nor blocks on a full pipe.
type queueOutputBuffer struct {
	data [queueOutputCapacity]byte
	used int
}

func (b *queueOutputBuffer) String() string { return string(b.data[:b.used]) }

func (b *queueOutputBuffer) Write(p []byte) (int, error) {
	n := len(p)
	b.used += copy(b.data[b.used:], p)
	return n, nil
}

// One Codex connector process is one route.
var ownQueueRouteID = localroom.NewRouteID("codex-queue")

// ownQueuePort hands the shared actor's saved formatted mail batch to Codex. The
// native queue owns turn-boundary scheduling; observed activity never gates it.
type ownQueuePort struct{ room *localRoom }

func (ownQueuePort) RouteID() string { return ownQueueRouteID }

func (ownQueuePort) ReplayMode() localroom.ReplayMode { return localroom.ReplayNewID }

func (ownQueuePort) Name() string                           { return "Codex" }
func (ownQueuePort) Capacity() int64                        { return ownQueueCapacity }
func (ownQueuePort) EncodedSize(p connectorchat.Prompt) int { return len(p.Text) }
func (ownQueuePort) State() localroom.DeliveryAppState      { return localroom.DeliveryAppState{} }
func (p ownQueuePort) ResumeBusy() bool                     { return !p.room.nativeIdle.Load() }
func (p ownQueuePort) Submit(ctx context.Context, prompt connectorchat.Prompt, _ bool) localroom.DeliveryResult {
	if prompt.Resume && p.ResumeBusy() {
		return localroom.DeliveryResult{Outcome: localroom.DeliveryNotTaken}
	}
	result := runNativeQueue(ctx, p.room.codexBinary, p.room.subject, prompt.Text)
	switch result.state {
	case "succeeded":
		ownQueueIdleDiagnosticOnce.Do(func() {
			p.room.LogDiagnostic("Codex reads new Teamup messages at once while this conversation is open in Codex. While it isn't open, they wait until you next send it a message there.")
		})
		return localroom.DeliveryResult{Outcome: localroom.DeliveryAccepted, NativeID: result.submissionID}
	case "failed":
		return localroom.DeliveryResult{Outcome: localroom.DeliveryRefused, Err: errors.New(result.summary)}
	default:
		return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain, Err: errors.New(result.summary)}
	}
}
func (ownQueuePort) Lookup(context.Context, connectorchat.LandingBatch) localroom.DeliveryResult {
	// Codex provides no restart check on this route. The shared delivery actor owns replay.
	return localroom.DeliveryResult{Outcome: localroom.DeliveryUncertain}
}

func (room *localRoom) observeOwnSession(ctx context.Context) {
	ticker := time.NewTicker(nativeActivityPollInterval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		room.refreshRolloutActivity(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-room.wake:
		}
	}
}

func runNativeQueue(parent context.Context, binary, subject, message string) nativeQueueOutcome {
	ctx, cancel := context.WithTimeout(parent, queueCommandTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "queue", "--thread", subject, "--message", message)
	var stdout, stderr queueOutputBuffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Start(); err != nil {
		return nativeQueueOutcome{state: "failed", code: "native_not_started", summary: fmt.Sprintf("Codex couldn't be started: %s.", err)}
	}
	err := command.Wait()
	if ctx.Err() != nil {
		return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "Codex didn't answer within 30 s; the mail will be handed over again."}
	}
	if err == nil {
		if id, ok := parseQueueSuccess(stdout.String(), subject); ok {
			return nativeQueueOutcome{state: "succeeded", code: "native_queue_accepted", submissionID: id}
		}
		return nativeQueueOutcome{state: "failed", code: "native_not_accepted", summary: "Codex didn't confirm the mail was queued."}
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return nativeQueueOutcome{state: "failed", code: "native_not_accepted", summary: fmt.Sprintf("Codex didn't accept the mail: %s.", line)}
		}
	}
	return nativeQueueOutcome{state: "failed", code: "native_not_accepted", summary: fmt.Sprintf("Codex didn't accept the mail (exit %d).", command.ProcessState.ExitCode())}
}

func parseQueueSuccess(output, _ string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		if rest, ok := strings.CutPrefix(line, "Queued message "); ok {
			if fields := strings.Fields(rest); len(fields) > 0 {
				return fields[0], true
			}
		}
	}
	return "", false
}
