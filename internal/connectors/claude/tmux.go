package claude

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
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
)

var tmuxPanePattern = regexp.MustCompile(`^%[0-9]+$`)

const (
	tmuxPasteSettleDelay  = 150 * time.Millisecond
	tmuxInspectionTimeout = 3 * time.Second
)

type TmuxSubmitter struct {
	executable string
	pane       string
	ancestor   int
	mu         sync.Mutex
}

func NewTmuxSubmitterFromEnvironment(getenv func(string) string) (*TmuxSubmitter, error) {
	if getenv == nil {
		return nil, errors.New("environment reader is required")
	}
	pane := getenv("TMUX_PANE")
	if !tmuxPanePattern.MatchString(pane) || getenv("TMUX") == "" {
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
	ancestor, err := submitter.inspectPane(inspectionCtx)
	if err != nil || !processDescendsFrom(os.Getpid(), ancestor) {
		return nil, errors.New("tmux pane does not own this Claude connector process")
	}
	submitter.ancestor = ancestor
	return submitter, nil
}

func (submitter *TmuxSubmitter) Submit(ctx context.Context, prompt string) error {
	if prompt == "" || len(prompt) > driverMaximumText || strings.IndexByte(prompt, 0) >= 0 {
		return &DriverError{Operation: "validate-terminal-input", DefiniteNoEffect: true, Cause: errors.New("invalid bounded terminal prompt")}
	}
	submitter.mu.Lock()
	defer submitter.mu.Unlock()
	ancestor, err := submitter.inspectPane(ctx)
	if err != nil || ancestor != submitter.ancestor || !processDescendsFrom(os.Getpid(), ancestor) {
		return &DriverError{Operation: "verify-pane", DefiniteNoEffect: true, Cause: errors.New("bound tmux pane is unavailable")}
	}
	name, err := randomTmuxBufferName()
	if err != nil {
		return &DriverError{Operation: "create-buffer-name", DefiniteNoEffect: true, Cause: err}
	}
	load := exec.CommandContext(ctx, submitter.executable, "load-buffer", "-b", name, "-")
	load.Stdin = strings.NewReader(prompt)
	cleanup := func() {
		command := exec.Command(submitter.executable, "delete-buffer", "-b", name)
		_ = command.Run()
	}
	if err = load.Run(); err != nil {
		cleanup()
		return &DriverError{Operation: "load-buffer", DefiniteNoEffect: true, Cause: err}
	}
	// -p asks tmux to wrap the bytes in bracketed-paste markers when the pane
	// enabled that terminal mode. Claude then keeps embedded newlines inside one
	// composer input instead of interpreting them as separate key presses.
	paste := exec.CommandContext(ctx, submitter.executable, "paste-buffer", "-p", "-d", "-b", name, "-t", submitter.pane)
	if err = paste.Run(); err != nil {
		cleanup()
		return &DriverError{Operation: "paste-buffer", OutcomeUnknown: true, Cause: err}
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
		return &DriverError{Operation: "settle-paste", OutcomeUnknown: true, Cause: ctx.Err()}
	case <-timer.C:
	}
	enter := exec.CommandContext(ctx, submitter.executable, "send-keys", "-t", submitter.pane, "Enter")
	if err = enter.Run(); err != nil {
		return &DriverError{Operation: "submit-enter", OutcomeUnknown: true, Cause: err}
	}
	return nil
}

func (submitter *TmuxSubmitter) inspectPane(ctx context.Context) (int, error) {
	command := exec.CommandContext(ctx, submitter.executable, "display-message", "-p", "-t", submitter.pane, "#{pane_id}\t#{pane_pid}")
	output, err := command.Output()
	if err != nil || len(output) > 256 {
		return 0, errors.New("inspect tmux pane")
	}
	fields := strings.Split(strings.TrimSpace(string(output)), "\t")
	if len(fields) != 2 || fields[0] != submitter.pane {
		return 0, errors.New("tmux returned a different pane")
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil || pid < 1 {
		return 0, errors.New("tmux returned an invalid pane process")
	}
	return pid, nil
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

func randomTmuxBufferName() (string, error) {
	value := make([]byte, 12)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate tmux buffer name: %w", err)
	}
	return "teamup-" + hex.EncodeToString(value), nil
}

var _ TerminalSubmitter = (*TmuxSubmitter)(nil)
