package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const (
	tmuxPasteSettleDelay  = 150 * time.Millisecond
	tmuxInspectionTimeout = 3 * time.Second
)

// tmuxError is a failed hand-over; definite means nothing reached the pane.
type tmuxError struct {
	definite bool
	text     string
}

func (e *tmuxError) Error() string { return e.text }

// tmuxRunner runs one tmux command, feeding stdin, and returns its exit code.
type tmuxRunner func(ctx context.Context, args []string, stdin string) (int, error)

func execTmux(executable string) tmuxRunner {
	return func(ctx context.Context, args []string, stdin string) (int, error) {
		command := exec.CommandContext(ctx, executable, args...)
		if stdin != "" {
			command.Stdin = strings.NewReader(stdin)
		}
		err := command.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), err
		}
		if err != nil {
			return -1, err
		}
		return 0, nil
	}
}

// tmuxSubmitter hands a prompt to the pane as a bracketed paste plus Enter (AB-6).
type tmuxSubmitter struct {
	run    tmuxRunner
	pane   string
	settle time.Duration
	mu     sync.Mutex
}

func (s *tmuxSubmitter) submit(ctx context.Context, prompt connectorchat.Prompt) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := promptBatchID(prompt)
	if id == "" {
		return &tmuxError{definite: true, text: "invalid Teamup batch header"}
	}
	name := "teamup-" + strings.TrimPrefix(id, "bat_")
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), tmuxInspectionTimeout)
		defer cancel()
		_, _ = s.run(cleanupCtx, []string{"delete-buffer", "-b", name}, "")
	}
	if code, err := s.run(ctx, []string{"load-buffer", "-b", name, "-"}, prompt.Text); err != nil {
		cleanup()
		return tmuxFailure("load-buffer", code, true)
	}
	// -p wraps the bytes in bracketed-paste markers, -r keeps line feeds as
	// line feeds, as the recorded byte-exact arms sent them.
	if code, err := s.run(ctx, []string{"paste-buffer", "-p", "-r", "-d", "-b", name, "-t", s.pane}, ""); err != nil {
		cleanup()
		return tmuxFailure("paste-buffer", code, true)
	}
	timer := time.NewTimer(s.settle)
	select {
	case <-ctx.Done():
		timer.Stop()
		cleanup()
		return &tmuxError{text: ctx.Err().Error()}
	case <-timer.C:
	}
	if code, err := s.run(ctx, []string{"send-keys", "-t", s.pane, "Enter"}, ""); err != nil {
		cleanup()
		return tmuxFailure("send-keys", code, false)
	}
	return nil
}

func tmuxFailure(command string, code int, definite bool) error {
	return &tmuxError{definite: definite, text: fmt.Sprintf("Antigravity didn't take the mail: tmux %s failed (exit %d).", command, code)}
}

// newTmuxSubmitter checks the pane is usable (AB-3) and returns its submitter.
func newTmuxSubmitter(pane string, parent int) (*tmuxSubmitter, error) {
	if pane == "" {
		return nil, errors.New("Antigravity is not running in a tmux pane")
	}
	executable, err := exec.LookPath("tmux")
	if err != nil {
		return nil, errors.New("tmux executable is unavailable")
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return nil, errors.New("resolve tmux executable")
	}
	if executable, err = filepath.Abs(executable); err != nil {
		return nil, errors.New("resolve tmux executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxInspectionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, executable, "display-message", "-p", "-t", pane, "#{pane_id} #{pane_pid}").Output()
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != pane {
		return nil, errors.New("tmux returned a different pane")
	}
	ancestor, err := strconv.Atoi(fields[1])
	if err != nil || ancestor <= 0 || !processDescendsFrom(parent, ancestor) {
		return nil, errors.New("it isn't running this Antigravity")
	}
	return &tmuxSubmitter{run: execTmux(executable), pane: pane, settle: tmuxPasteSettleDelay}, nil
}

func processDescendsFrom(process, ancestor int) bool {
	for steps := 0; steps < 256 && process > 0; steps++ {
		if process == ancestor {
			return true
		}
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(process), "stat"))
		if err != nil {
			return false
		}
		closing := bytes.LastIndexByte(data, ')')
		if closing < 0 {
			return false
		}
		fields := strings.Fields(string(data[closing+1:]))
		if len(fields) < 2 {
			return false
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil || parent == process {
			return false
		}
		process = parent
	}
	return false
}
