package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

const maxStatusLineInputBytes = 1 << 20

// RunStatusLine is Teamup's Claude status-line wrapper. It records the
// session's runtime observations from the documented input, then runs the
// user's own status-line command with the same input and passes its output
// and exit code through unchanged. inner is the wrapped project command
// (--then); when empty, the user-scope statusLine command runs, if any.
// Recording never changes what the status line shows.
func RunStatusLine(ctx context.Context, inner string, input io.Reader, output, diagnostics io.Writer) int {
	// Every item is dated at the wrapper's entry.
	observed := time.Now().UTC()
	data, err := io.ReadAll(io.LimitReader(input, maxStatusLineInputBytes+1))
	if err != nil {
		fmt.Fprintf(diagnostics, "teamup: Claude status-line input unreadable: %v\n", err)
	}
	if len(data) <= maxStatusLineInputBytes {
		if err := recordStatusLine(data, observed); err != nil {
			fmt.Fprintf(diagnostics, "teamup: Claude runtime record not written: %v\n", err)
		}
	}
	// The inner command receives the input exactly, including any part past
	// the recording bound.
	stdin := io.MultiReader(bytes.NewReader(data), input)
	if inner == "" {
		inner = userStatusLineCommand()
	}
	if inner == "" {
		_, _ = io.Copy(io.Discard, stdin)
		return 0
	}
	// Claude cancels an in-flight status script on a new update. The inner
	// command runs in its own process group, which is killed when ctx ends
	// (the wrapper got a catchable signal); see isolateStatusLineCommand.
	command := exec.CommandContext(ctx, "sh", "-c", inner)
	command.Stdin, command.Stdout, command.Stderr = stdin, output, diagnostics
	runtime.LockOSThread() // the parent-death signal follows the starting thread
	defer runtime.UnlockOSThread()
	isolateStatusLineCommand(command)
	err = command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	default:
		fmt.Fprintf(diagnostics, "teamup: status-line command failed: %v\n", err)
		return 1
	}
}

// recordStatusLine writes the input's runtime items to the record of the
// Teamup project Claude was launched in. Malformed input and a directory
// outside any project record nothing.
func recordStatusLine(data []byte, observed time.Time) error {
	var input statusLineInput
	if json.Unmarshal(data, &input) != nil {
		return nil
	}
	if canonical, err := canonicalSubject(input.SessionID); err != nil || canonical != input.SessionID {
		return nil
	}
	directory := input.Cwd
	if input.Workspace != nil && input.Workspace.ProjectDir != "" {
		directory = input.Workspace.ProjectDir
	}
	if directory == "" {
		return nil
	}
	selected, err := project.Discover(context.Background(), directory)
	if err != nil {
		return nil
	}
	patch, problems := statusLineRuntime(input, observed)
	if err := writeRuntimeRecord(selected.Root, input.SessionID, patch, false); err != nil {
		return errors.Join(problems, err)
	}
	return problems
}

// userStatusLine returns the user-scope statusLine object from
// $CLAUDE_CONFIG_DIR/settings.json (default ~/.claude/settings.json), or nil.
func userStatusLine() map[string]any {
	directory := os.Getenv("CLAUDE_CONFIG_DIR")
	if directory == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		directory = filepath.Join(home, ".claude")
	}
	data, err := os.ReadFile(filepath.Join(directory, "settings.json"))
	if err != nil {
		return nil
	}
	var settings struct {
		StatusLine map[string]any `json:"statusLine"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // numbers copied into project settings stay as written
	if decoder.Decode(&settings) != nil {
		return nil
	}
	return settings.StatusLine
}

// userStatusLineCommand returns the user-scope statusLine command, read on
// each run so a later change applies. An owned wrapper is never returned: it
// would run itself.
func userStatusLineCommand() string {
	object := userStatusLine()
	command, _ := object["command"].(string)
	if object["type"] != "command" || command == "" {
		return ""
	}
	if _, _, owned := parseStatusLineCommand(command); owned {
		return ""
	}
	return command
}
