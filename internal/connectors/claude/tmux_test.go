package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestTmuxCancelledPasteSettleCleansBuffer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake tmux executable is a POSIX shell script")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	executable := filepath.Join(dir, "tmux")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" >> %q\n", log)
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	submitter := &TmuxSubmitter{executable: executable, pane: "%7"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- submitter.Submit(ctx, ownTestPrompt().Text) }()
	deadline := time.After(2 * time.Second)
	for {
		calls, _ := os.ReadFile(log)
		if strings.Contains(string(calls), "paste-buffer\n") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("Submit returned before cancellation: %v", err)
		case <-deadline:
			t.Fatal("paste-buffer was not called")
		case <-time.After(time.Millisecond):
		}
	}
	// Let the fake paste command exit; cancellation must interrupt settling,
	// rather than killing paste-buffer itself.
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		var driver *DriverError
		if !errors.As(err, &driver) || driver.Operation != "settle-paste" || !driver.OutcomeUnknown || driver.DefiniteNoEffect || !errors.Is(err, context.Canceled) {
			t.Fatalf("Submit error = %#v; want uncertain settle-paste cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Submit did not return after cancellation")
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(calls) != "load-buffer\npaste-buffer\ndelete-buffer\n" {
		t.Errorf("calls = %q; want load, paste, exactly one cleanup and no Enter", calls)
	}
}

func TestTmuxHungCleanupIsBoundedAndReleasesSubmitter(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "cleanup-pid")
	executable := filepath.Join(dir, "tmux")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\nload-buffer) exit 7;;\ndelete-buffer) echo $$ > %q; exec sleep 30;;\nesac\n", pidFile)
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	submitter := &TmuxSubmitter{executable: executable, pane: "%7"}
	done := make(chan error, 1)
	go func() { done <- submitter.Submit(context.Background(), ownTestPrompt().Text) }()
	select {
	case err := <-done:
		var driver *DriverError
		if !errors.As(err, &driver) || driver.Operation != "load-buffer" || !driver.DefiniteNoEffect {
			t.Errorf("Submit error = %#v; want original load-buffer refusal", err)
		}
	case <-time.After(tmuxInspectionTimeout + 2*time.Second):
		t.Error("hung cleanup blocked Submit beyond the inspection bound")
		// Stop exactly the fake cleanup process, including on the fail-first run.
		data, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		_ = process.Kill()
		<-done
	}
	if !submitter.mu.TryLock() {
		t.Fatal("Submit retained its mutex after cleanup")
	}
	submitter.mu.Unlock()
}

func TestTmuxCommandFailureOutcomesAndCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake tmux executable is a POSIX shell script")
	}
	for _, command := range []string{"load-buffer", "paste-buffer", "send-keys"} {
		t.Run(command, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "calls")
			executable := filepath.Join(dir, "tmux")
			script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$1\" >> %q\n[ \"$1\" != %q ] || exit 7\n[ \"$1\" != delete-buffer ] || exit 9\n", log, command)
			if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			submitter := &TmuxSubmitter{executable: executable, pane: "%7"}
			var submitErr error
			port := newOwnDeliveryPort(testSessionID, "tmux", func(ctx context.Context, prompt connectorchat.Prompt) error {
				submitErr = submitter.Submit(ctx, prompt.Text)
				return submitErr
			})
			got := port.Submit(context.Background(), ownTestPrompt(), false)
			want := localroom.DeliveryRefused
			if command == "send-keys" {
				want = localroom.DeliveryUncertain
			}
			if got.Outcome != want {
				t.Errorf("outcome = %s; want %s", got.Outcome, want)
			}
			var driver *DriverError
			if !errors.As(submitErr, &driver) || driver.Operation != command || driver.DefiniteNoEffect != (command != "send-keys") || driver.OutcomeUnknown != (command == "send-keys") {
				t.Errorf("submit error = %#v", submitErr)
			}
			if command != "send-keys" && got.Err.Error() != fmt.Sprintf("Claude Code didn't take the mail: tmux %s failed (exit 7).", command) {
				t.Errorf("refusal = %v", got.Err)
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			steps := []string{"load-buffer", "paste-buffer", "send-keys"}
			var wantCalls []string
			for _, step := range steps {
				wantCalls = append(wantCalls, step)
				if step == command {
					break
				}
			}
			wantCalls = append(wantCalls, "delete-buffer")
			if string(calls) != strings.Join(wantCalls, "\n")+"\n" {
				t.Errorf("calls = %q; want %q", calls, wantCalls)
			}
		})
	}
}
