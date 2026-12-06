package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

type fakeTerminalSubmitter struct {
	mu        sync.Mutex
	prompts   chan string
	err       error
	submitted []string
}

func (submitter *fakeTerminalSubmitter) Submit(_ context.Context, prompt string) error {
	submitter.mu.Lock()
	submitter.submitted = append(submitter.submitted, prompt)
	submitter.mu.Unlock()
	if submitter.prompts != nil {
		submitter.prompts <- prompt
	}
	return submitter.err
}

func TestTmuxSubmitterBindsInheritedPaneAndPreservesEffectBoundary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("this fixture exercises the Unix tmux pane and socket")
	}
	directory := t.TempDir()
	executable := filepath.Join(directory, "tmux")
	logPath := filepath.Join(directory, "calls.log")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$TEAMUP_TEST_TMUX_LOG"
case "$1" in
  display-message)
    printf '%%7 %s\n' "$TEAMUP_TEST_TMUX_PID"
    ;;
  load-buffer)
    cat >/dev/null
    ;;
  paste-buffer)
    [ "${TEAMUP_TEST_TMUX_FAIL-}" != paste-buffer ]
    ;;
  send-keys)
    [ "${TEAMUP_TEST_TMUX_FAIL-}" != send-keys ]
    ;;
  delete-buffer)
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", filepath.Join(directory, "socket")+",1,0")
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("TEAMUP_TEST_TMUX_LOG", logPath)
	t.Setenv("TEAMUP_TEST_TMUX_PID", fmt.Sprint(os.Getppid()))

	submitter, err := NewTmuxSubmitterFromEnvironment(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := submitter.Submit(context.Background(), ownTestPrompt().Text); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil || string(calls) != "display-message -p -t %7 #{pane_id} #{pane_pid}\nload-buffer -b teamup-00000000000000000000000001 -\npaste-buffer -p -d -b teamup-00000000000000000000000001 -t %7\nsend-keys -t %7 Enter\n" {
		t.Fatalf("calls = %q, err=%v", calls, err)
	}
	t.Setenv("TEAMUP_TEST_TMUX_FAIL", "paste-buffer")
	err = submitter.Submit(context.Background(), ownTestPrompt().Text)
	var failure *DriverError
	if !errors.As(err, &failure) || !failure.DefiniteNoEffect || failure.OutcomeUnknown {
		t.Fatalf("paste failure = %#v", err)
	}
}

func TestTmuxSubmitterRejectsUnboundEnvironment(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	for _, pane := range []string{"", "7", "%wrong"} {
		t.Run(pane, func(t *testing.T) {
			values := map[string]string{"TMUX": "socket", "TMUX_PANE": pane}
			if _, err := NewTmuxSubmitterFromEnvironment(func(name string) string { return values[name] }); err == nil {
				t.Fatal("unbound tmux environment was accepted")
			}
		})
	}
}
