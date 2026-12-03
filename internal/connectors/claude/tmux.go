package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

var tmuxBatchHeader = regexp.MustCompile(`^Teamup mail(: (1 message|[0-9]+ messages))? · batch bat_([0-9a-z]{26})$`)

const (
	tmuxPasteSettleDelay  = 150 * time.Millisecond
	tmuxInspectionTimeout = 3 * time.Second
)

type TerminalSubmitter interface {
	Submit(context.Context, string) error
}

type TmuxSubmitter struct {
	executable string
	pane       string
	mu         sync.Mutex
}

func NewTmuxSubmitterFromEnvironment(getenv func(string) string) (*TmuxSubmitter, error) {
	if getenv == nil {
		return nil, errors.New("environment reader is required")
	}
	pane := getenv("TMUX_PANE")
	if pane == "" {
		return nil, errors.New("Claude is not running in a tmux pane")
	}
	executable, err := exec.LookPath("tmux")
	if err != nil {
		return nil, errors.New("tmux executable is unavailable")
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, errors.New("resolve tmux executable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return nil, errors.New("resolve tmux executable")
	}
	submitter := &TmuxSubmitter{executable: executable, pane: pane}
	inspectionCtx, cancel := context.WithTimeout(context.Background(), tmuxInspectionTimeout)
	defer cancel()
	if err := submitter.inspectPane(inspectionCtx); err != nil {
		return nil, err
	}
	return submitter, nil
}

func (submitter *TmuxSubmitter) Submit(ctx context.Context, prompt string) error {
	if prompt == "" || strings.IndexByte(prompt, 0) >= 0 {
		return &DriverError{Operation: "validate-terminal-input", DefiniteNoEffect: true, Cause: errors.New("invalid bounded terminal prompt")}
	}
	submitter.mu.Lock()
	defer submitter.mu.Unlock()

	match := tmuxBatchHeader.FindStringSubmatch(deliveryHeader(prompt))
	var name string
	if prompt == connectorchat.LimitResumeNote {
		id, err := identity.Generate("bat")
		if err != nil {
			return &DriverError{Operation: "validate-terminal-input", DefiniteNoEffect: true, Cause: err}
		}
		name = "teamup-" + strings.TrimPrefix(id, "bat_")
	} else if match != nil {
		name = "teamup-" + match[3]
	} else {
		return &DriverError{Operation: "validate-terminal-input", DefiniteNoEffect: true, Cause: errors.New("invalid Teamup batch header")}
	}

	load := exec.CommandContext(ctx, submitter.executable, "load-buffer", "-b", name, "-")
	load.Stdin = strings.NewReader(prompt)
	cleanup := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), tmuxInspectionTimeout)
		defer cancel()
		command := exec.CommandContext(cleanupCtx, submitter.executable, "delete-buffer", "-b", name)
		_ = command.Run()
	}
	if err := load.Run(); err != nil {
		cleanup()
		return tmuxFailure("load-buffer", err)
	}
	// -p asks tmux to wrap the bytes in bracketed-paste markers when the pane
	// enabled that terminal mode. Claude then keeps embedded newlines inside one
	// composer input instead of interpreting them as separate key presses.
	paste := exec.CommandContext(ctx, submitter.executable, "paste-buffer", "-p", "-d", "-b", name, "-t", submitter.pane)
	if err := paste.Run(); err != nil {
		cleanup()
		return tmuxFailure("paste-buffer", err)
	}
	// tmux returning only means it wrote the bracketed-paste bytes to the pane.
	// Give Claude's terminal UI a bounded moment to consume the complete paste
	// before sending Enter, otherwise Enter can become part of the pasted text.
	timer := time.NewTimer(tmuxPasteSettleDelay)
	select {
	case <-ctx.Done():
		if !timer.Stop() {
			<-timer.C
		}
		cleanup()
		return &DriverError{Operation: "settle-paste", OutcomeUnknown: true, Cause: ctx.Err()}
	case <-timer.C:
	}
	enter := exec.CommandContext(ctx, submitter.executable, "send-keys", "-t", submitter.pane, "Enter")
	if err := enter.Run(); err != nil {
		cleanup()
		return tmuxFailure("send-keys", err)
	}
	return nil
}

func (submitter *TmuxSubmitter) inspectPane(ctx context.Context) error {
	command := exec.CommandContext(ctx, submitter.executable, "display-message", "-p", "-t", submitter.pane, "#{pane_id} #{pane_pid}")
	output, err := command.Output()
	if err != nil {
		return err
	}
	fields := strings.Fields(string(output))
	if len(fields) != 2 || fields[0] != submitter.pane {
		return errors.New("tmux returned a different pane")
	}
	ancestor, err := strconv.Atoi(fields[1])
	if err != nil || ancestor <= 0 || !tmuxPaneOwnsProcess(ctx, os.Getppid(), ancestor) {
		return errors.New("it isn't running this Claude Code")
	}
	return nil
}

func tmuxPaneOwnsProcess(ctx context.Context, process, ancestor int) bool {
	seen := make(map[int]bool)
	for process > 0 && !seen[process] {
		if process == ancestor {
			return true
		}
		if process == 1 {
			return false
		}
		seen[process] = true
		output, err := exec.CommandContext(ctx, "ps", "-o", "ppid=", "-p", strconv.Itoa(process)).Output()
		if err != nil {
			return false
		}
		process, err = strconv.Atoi(strings.TrimSpace(string(output)))
		if err != nil {
			return false
		}
	}
	return false
}

func tmuxFailure(command string, err error) error {
	status := -1
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	}
	uncertain := command == "send-keys"
	return &DriverError{Operation: command, DefiniteNoEffect: !uncertain, OutcomeUnknown: uncertain, Cause: fmt.Errorf("Claude Code didn't take the mail: tmux %s failed (exit %d).", command, status)}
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

var _ TerminalSubmitter = (*TmuxSubmitter)(nil)
