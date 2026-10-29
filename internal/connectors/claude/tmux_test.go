package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestTmuxCommandFailureOutcomesAndCleanup(t *testing.T) {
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
