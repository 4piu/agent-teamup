package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

type mcpLaunch struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	CWD     string            `json:"cwd"`
	Env     map[string]string `json:"env"`
	EnvVars []string          `json:"env_vars"`
}

type mcpProcess struct {
	command *exec.Cmd
	input   io.WriteCloser
	reads   chan mcpRead
	stop    chan struct{}
	nextID  int64
	closed  bool
}

type mcpRead struct {
	line []byte
	err  error
}

func launchTeamupMCP(raw json.RawMessage) (*mcpProcess, error) {
	var overlay struct {
		Servers map[string]mcpLaunch `json:"mcp_servers"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &overlay) != nil {
		return nil, nil
	}
	launch, present := overlay.Servers["teamup"]
	if !present {
		return nil, nil
	}
	if !filepath.IsAbs(launch.Command) || !filepath.IsAbs(launch.CWD) {
		return nil, errors.New("fixture MCP launch paths must be absolute")
	}
	command := exec.Command(launch.Command, launch.Args...)
	command.Dir = launch.CWD
	command.Env = selectedEnvironment(launch)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	command.Stderr = io.Discard
	if err = command.Start(); err != nil {
		return nil, err
	}
	process := &mcpProcess{command: command, input: input, reads: make(chan mcpRead, 1), stop: make(chan struct{}), nextID: 1}
	reader := bufio.NewReaderSize(output, maxProtocolLine+1)
	go func() {
		for {
			line, readErr := reader.ReadBytes('\n')
			select {
			case process.reads <- mcpRead{line: line, err: readErr}:
			case <-process.stop:
				return
			}
			if readErr != nil {
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = process.initialize(ctx); err != nil {
		process.close()
		return nil, err
	}
	return process, nil
}

func selectedEnvironment(launch mcpLaunch) []string {
	current := make(map[string]string)
	for _, name := range launch.EnvVars {
		if value, present := os.LookupEnv(name); present {
			current[name] = value
		}
	}
	for name, value := range launch.Env {
		current[name] = value
	}
	result := make([]string, 0, len(current))
	for name, value := range current {
		result = append(result, name+"="+value)
	}
	return result
}

func (process *mcpProcess) initialize(ctx context.Context) error {
	if _, err := process.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "fixture-codex-app-server", "version": "1"},
	}); err != nil {
		return err
	}
	return process.write(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}})
}

func (process *mcpProcess) attach(ctx context.Context, threadID, source string) error {
	response, err := process.call(ctx, "tools/call", map[string]any{
		"name":      "attach",
		"arguments": map[string]any{"native_subject": threadID, "source": source},
		"_meta":     map[string]any{"threadId": threadID},
	})
	if err != nil {
		return err
	}
	var result struct {
		IsError    bool `json:"isError"`
		Structured struct {
			Attached      bool   `json:"attached"`
			NativeSubject string `json:"native_subject"`
		} `json:"structuredContent"`
	}
	if json.Unmarshal(response, &result) != nil || result.IsError || !result.Structured.Attached || result.Structured.NativeSubject != threadID {
		return fmt.Errorf("fixture MCP attach returned %s", response)
	}
	return nil
}

// Decision: the fixture agent reads its inbox after a content-free wake.
// Serves: exercise successive wakes through the real agent tool, without
// inventing a connector receipt or an acknowledgment. Evidence: a current
// session inbox read clears the server's outstanding hint. Alternative:
// operator reads cannot clear it and would not model the agent. Cost: one
// bounded MCP call per wake, and an observable fixture ledger barrier.
func (process *mcpProcess) readMailbox(ctx context.Context, threadID string) error {
	response, err := process.call(ctx, "tools/call", map[string]any{
		"name": "inbox", "arguments": map[string]any{"limit": 100},
		"_meta": map[string]any{"threadId": threadID},
	})
	if err != nil {
		return err
	}
	var result struct {
		IsError bool                          `json:"isError"`
		Content []struct{ Type, Text string } `json:"content"`
	}
	if json.Unmarshal(response, &result) != nil || result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" {
		return fmt.Errorf("fixture inbox returned %s", response)
	}
	return nil
}

func (process *mcpProcess) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := process.nextID
	process.nextID++
	if err := process.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case received := <-process.reads:
		if received.err != nil || len(received.line) > maxProtocolLine {
			return nil, errors.New("fixture MCP response was lost")
		}
		var response struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      int64           `json:"id"`
			Result  json.RawMessage `json:"result"`
			Error   *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(received.line, &response) != nil || response.JSONRPC != "2.0" || response.ID != id {
			return nil, errors.New("fixture MCP response was invalid")
		}
		if response.Error != nil {
			return nil, fmt.Errorf("fixture MCP error %d: %s", response.Error.Code, response.Error.Message)
		}
		if len(response.Result) == 0 {
			return nil, errors.New("fixture MCP response omitted result")
		}
		return response.Result, nil
	}
}

func (process *mcpProcess) write(value any) error {
	line, err := marshalLine(value)
	if err != nil {
		return err
	}
	_, err = process.input.Write(line)
	return err
}

func (process *mcpProcess) close() {
	if process == nil || process.closed {
		return
	}
	process.closed = true
	close(process.stop)
	_ = process.input.Close()
	wait := make(chan error, 1)
	go func() { wait <- process.command.Wait() }()
	select {
	case <-wait:
		return
	case <-time.After(time.Second):
	}
	_ = syscall.Kill(-process.command.Process.Pid, syscall.SIGTERM)
	select {
	case <-wait:
		return
	case <-time.After(time.Second):
	}
	_ = syscall.Kill(-process.command.Process.Pid, syscall.SIGKILL)
	select {
	case <-wait:
	case <-time.After(time.Second):
	}
}

func writeCodexSessionMetadata(threadID string) error {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		return nil
	}
	directory := filepath.Join(home, "sessions", "2026", "09", "20")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	path := filepath.Join(directory, "rollout-2026-09-20T00-00-00-"+threadID+".jsonl")
	payload, err := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]any{"id": threadID, "source": "exec"}})
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(payload, '\n'), 0o600)
}
