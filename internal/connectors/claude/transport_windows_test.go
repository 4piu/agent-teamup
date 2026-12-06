package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestWindowsClaudePipeRefusesUnrelatedServer(t *testing.T) {
	t.Setenv(claudeMessagingTokenEnvironment, "fixture")
	for _, address := range []string{"C:/not-a-pipe", "\\\\remote\\pipe\\LOCAL\\cc-msg-123", "\\\\.\\pipe\\LOCAL\\child\\extra", claudePipePrefix} {
		t.Setenv(claudeMessagingSocketEnvironment, address)
		if _, err := NewSocketSubmitterFromEnvironment(os.Getenv); err == nil {
			t.Fatalf("accepted %q", address)
		}
	}
	address := fmt.Sprintf("%scc-msg-%x", claudePipePrefix, os.Getpid())
	listener, err := localruntime.ListenUserPipe(address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv(claudeMessagingSocketEnvironment, address)
	submitter, err := NewSocketSubmitterFromEnvironment(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	err = submitter.Submit(t.Context(), "must not arrive")
	var refused *DriverError
	if !errors.As(err, &refused) || refused.Operation != "verify-peer" || !refused.DefiniteNoEffect {
		t.Fatalf("same-process listener refusal: %v", err)
	}
}

func TestWindowsClaudeStatusLineUsesItsGitBashParent(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_STATUS_LINE_CHILD") == "1" {
		os.Exit(RunStatusLine(t.Context(), "test -n \"$BASH_VERSION\" && printf 'bash fixture'", strings.NewReader("{}"), os.Stdout, os.Stderr))
	}
	bash := filepath.Join(os.Getenv("ProgramFiles"), "Git", "usr", "bin", "bash.exe")
	if _, err := os.Stat(bash); err != nil {
		t.Skip("requires Git for Windows bash.exe, the native Claude hook shell")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bash, "-c", "\"$TEAMUP_TEST_STATUS_LINE_EXE\" -test.run=^TestWindowsClaudeStatusLineUsesItsGitBashParent$; exit $?")
	cmd.Env = append(os.Environ(), "TEAMUP_TEST_STATUS_LINE_CHILD=1", "TEAMUP_TEST_STATUS_LINE_EXE="+filepath.ToSlash(self))
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "bash fixture" {
		t.Fatalf("status line = %q, %v", out, err)
	}
}

func TestWindowsClaudeStatusLineJobStopsItsShell(t *testing.T) {
	bash := filepath.Join(os.Getenv("ProgramFiles"), "Git", "usr", "bin", "bash.exe")
	if _, err := os.Stat(bash); err != nil {
		t.Skip("requires Git for Windows bash.exe to spawn a job descendant")
	}
	for _, test := range []struct {
		name, script, want string
		timeout            time.Duration
	}{
		{"shell exits", "/usr/bin/sleep 20 & printf 'done'", "done", 0},
		{"shell times out", "/usr/bin/sleep 20 & wait", "", 200 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			if test.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, test.timeout)
				defer cancel()
			}
			command := exec.CommandContext(ctx, bash, "-c", test.script)
			var output, diagnostic bytes.Buffer
			command.Stdout, command.Stderr = &output, &diagnostic
			command.WaitDelay = 3 * time.Second
			release, err := startStatusLineCommand(command)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			start := time.Now()
			if err := command.Wait(); (err != nil) != (test.timeout > 0) || output.String() != test.want {
				t.Fatalf("status shell = %q, stderr %q, %v", output.String(), diagnostic.String(), err)
			}
			if test.timeout > 0 && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("shell exited before the timeout: %v", ctx.Err())
			}
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Fatalf("status shell left its job running: %s", elapsed)
			}
		})
	}
}

func TestWindowsClaudeSubmitsToAncestorPipe(t *testing.T) {
	const endpoint = "TEAMUP_TEST_CLAUDE_PIPE"
	if address := os.Getenv(endpoint); address != "" {
		submitter, err := NewSocketSubmitterFromEnvironment(func(key string) string {
			switch key {
			case claudeMessagingSocketEnvironment:
				return address
			case claudeMessagingTokenEnvironment:
				return "fixture"
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := submitter.Submit(t.Context(), "hello"); err != nil {
			t.Fatal(err)
		}
		return
	}
	address := fmt.Sprintf("%scc-msg-%x", claudePipePrefix, os.Getpid())
	listener, err := localruntime.ListenUserPipe(address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type submission struct {
		data []byte
		err  error
	}
	result := make(chan submission, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- submission{err: err}
			return
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			result <- submission{err: err}
			return
		}
		data, err := io.ReadAll(io.LimitReader(conn, 1024))
		result <- submission{data, err}
	}()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, executable, "-test.run=^TestWindowsClaudeSubmitsToAncestorPipe$")
	child.Env = append(os.Environ(), endpoint+"="+address)
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("Claude submit child: %v\n%s", err, out)
	}
	select {
	case got := <-result:
		want := "{\"token\":\"fixture\",\"type\":\"auth\"}\n" +
			"{\"message\":{\"content\":\"hello\",\"role\":\"user\"},\"type\":\"user\"}\n"
		if got.err != nil || string(got.data) != want {
			t.Fatalf("wire = %q, %v; want %q", got.data, got.err, want)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
