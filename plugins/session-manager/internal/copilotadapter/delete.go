package copilotadapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

const deleteTimeout = 15 * time.Second

// DeleteSession is called after the host has stopped the worker.
func (a *Adapter) DeleteSession(ctx context.Context, subject adapter.Subject) error {
	ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
	defer cancel()
	if strings.TrimSpace(subject.Value) == "" {
		return errors.New("Copilot session.delete requires a session ID")
	}
	binary := a.Executable
	if binary == "" {
		binary = "copilot"
	}
	result, err := deleteSession(ctx, binary, a.Project, subject.Value)
	if err != nil {
		return fmt.Errorf("Copilot session.delete: %w", err)
	}
	var answer struct {
		Success *bool  `json:"success"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(result, &answer); err != nil || answer.Success == nil {
		return fmt.Errorf("Copilot session.delete returned an invalid result: %s", result)
	}
	if *answer.Success || sessionNotFound(answer.Error, subject.Value) {
		return nil
	}
	nativeErr := fmt.Errorf("Copilot session.delete refused: %s", result)
	if strings.Contains(answer.Error, "in use by another process") {
		// The host reports UserActionError.Text and logs other errors itself.
		log.Print(nativeErr)
		return &adapter.UserActionError{Text: "Copilot is still using this conversation.", Err: nativeErr}
	}
	return nativeErr
}

func sessionNotFound(message, sessionID string) bool {
	message = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(message), "."))
	id := strings.ToLower(sessionID)
	message = strings.TrimPrefix(message, "cannot delete session "+id+": ")
	switch message {
	case "not found", "session not found", "session was not found",
		"session " + id + " not found", "session " + id + " was not found", "session not found: " + id:
		return true
	default:
		return false
	}
}

func deleteSession(ctx context.Context, binary, project, sessionID string) (_ json.RawMessage, err error) {
	cmd := exec.CommandContext(ctx, binary, "--no-auto-update", "--sync-session=off", "--headless", "--stdio")
	cmd.Dir = project
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		// EOF can be the process's own exit. Let Wait report its exit status.
		naturalExit := errors.Is(err, io.EOF)
		if !naturalExit {
			_ = cmd.Cancel()
		}
		waitErr := cmd.Wait()
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if exit := cmd.ProcessState; err != nil && waitErr != nil && (naturalExit || exit.ExitCode() >= 0) {
			err = errors.Join(err, waitErr)
		}
	}()

	quotedID, _ := json.Marshal(sessionID)
	request := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"session.delete","params":{"sessionId":%s}}`, quotedID)
	// Keep stdin open until the answer. The SDK transport can stop dispatching
	// a request if stdin closes while that request is in flight.
	if _, err := fmt.Fprintf(stdin, "Content-Length: %d\r\n\r\n%s", len(request), request); err != nil {
		return nil, err
	}
	return deleteResponse(bufio.NewReader(stdout))
}

func deleteResponse(reader *bufio.Reader) (json.RawMessage, error) {
	for {
		body, err := readSDKFrame(reader)
		if err != nil {
			return nil, err
		}
		var response struct {
			ID      json.RawMessage `json:"id"`
			JSONRPC string          `json:"jsonrpc"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if json.Unmarshal(body, &response) != nil || response.JSONRPC != "2.0" {
			return nil, fmt.Errorf("invalid JSON-RPC envelope: %s", body)
		}
		if string(response.ID) != "1" {
			continue
		}
		if len(response.Error) != 0 {
			return nil, fmt.Errorf("JSON-RPC error: %s", response.Error)
		}
		return response.Result, nil
	}
}
