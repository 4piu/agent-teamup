//go:build acceptance

// Command copilot-acp-tee stands in for the `copilot` binary a managed worker
// launches (the host section's copilot_binary). It runs the program named in
// the file tee.real beside it with the same arguments and copies the ACP stream
// both ways unchanged, appending every line to the file named in tee.log with
// its direction and time. The settings are files, not environment variables:
// the core starts a service plugin with an allowlisted environment, so ambient
// variables never reach the host or this wrapper. The managed Copilot cases read stopReason and the order of prompts from that
// record, so no case depends on what the model chose to say.
//
// Log lines are JSON: {"t":RFC3339Nano,"pid":<tee pid>,"ev":"start"|"to"|"from"|"exit", ...}.
// "to" is host-to-Copilot, "from" is Copilot-to-host, "line" holds the raw
// JSON-RPC line; "start" carries cwd, args and the child's pid.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "copilot-acp-tee:", err)
		os.Exit(2)
	}
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(self), name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	real, logPath := read("tee.real"), read("tee.log")
	if real == "" || logPath == "" {
		fmt.Fprintln(os.Stderr, "copilot-acp-tee: tee.real and tee.log are required beside the wrapper")
		os.Exit(2)
	}
	for _, arg := range os.Args[1:] {
		// The delete helper speaks Content-Length frames with no line ends, which
		// a line copier would hold back. It is not the ACP stream, so run the
		// real program in its place and copy nothing.
		if arg == "--headless" {
			if err := syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ()); err != nil {
				fmt.Fprintln(os.Stderr, "copilot-acp-tee:", err)
				os.Exit(2)
			}
		}
	}
	logFile, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "copilot-acp-tee:", err)
		os.Exit(2)
	}
	var mu sync.Mutex
	record := func(fields map[string]any) {
		fields["t"] = time.Now().UTC().Format(time.RFC3339Nano)
		fields["pid"] = os.Getpid()
		raw, _ := json.Marshal(fields)
		mu.Lock()
		defer mu.Unlock()
		_, _ = logFile.Write(append(raw, '\n'))
	}
	cmd := exec.Command(real, os.Args[1:]...)
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	in, err := cmd.StdinPipe()
	if err != nil {
		os.Exit(2)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		os.Exit(2)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "copilot-acp-tee:", err)
		os.Exit(2)
	}
	cwd, _ := os.Getwd()
	record(map[string]any{"ev": "start", "cwd": cwd, "args": os.Args[1:], "child": cmd.Process.Pid})
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for s := range signals {
			_ = cmd.Process.Signal(s)
		}
	}()
	go func() {
		reader := bufio.NewReaderSize(os.Stdin, 1<<20)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				record(map[string]any{"ev": "to", "line": string(line)})
				if _, werr := in.Write(line); werr != nil {
					return
				}
			}
			if err != nil {
				_ = in.Close()
				return
			}
		}
	}()
	reader := bufio.NewReaderSize(out, 1<<20)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			record(map[string]any{"ev": "from", "line": string(line)})
			_, _ = os.Stdout.Write(line)
		}
		if err != nil {
			if err != io.EOF {
				record(map[string]any{"ev": "read_error", "error": err.Error()})
			}
			break
		}
	}
	code := 0
	if err := cmd.Wait(); err != nil {
		code = 1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	record(map[string]any{"ev": "exit", "code": code})
	os.Exit(code)
}
