//go:build !windows

// The SDK peer fixtures and reaping assertion use POSIX shell and signals.

package copilotadapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestDeleteSessionAlreadyGone(t *testing.T) {
	a := fakeDeleteAdapter(t, `notice='{"jsonrpc":"2.0","method":"session.idle","params":{}}'
printf 'Content-Length: %s\r\n\r\n%s' "${#notice}" "$notice"
printf '{"jsonrpc":"2.0","id":1,"result":{"success":true}}' > answer
if [ -f deleted ]; then
	printf '{"jsonrpc":"2.0","id":1,"result":{"success":false,"error":"Session file not found for example-id"}}' > answer
fi
touch deleted
printf 'Content-Length: %s\r\n\r\n' "$(wc -c < answer)"
cat answer
exec sleep 60
`)
	subject := adapter.Subject{Namespace: "copilot", Value: "example-id"}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := a.DeleteSession(context.Background(), subject); err != nil {
			t.Fatalf("delete %d: %v", attempt, err)
		}
		checkDeleteProcessReaped(t, a.Project)
	}
	if err := a.ArchiveSession(context.Background(), subject); !errors.Is(err, adapter.ErrUnsupported) {
		t.Fatalf("archive error = %v, want unsupported", err)
	}
}

func TestDeleteSessionInUse(t *testing.T) {
	var hostLog bytes.Buffer
	oldLog := log.Writer()
	log.SetOutput(&hostLog)

	const refusal = "Cannot delete session example-id: it is currently in use by another process."
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"result":{"success":false,"error":%q}}`, refusal)
	a := fakeDeleteAdapter(t, fmt.Sprintf("printf 'Content-Length: %d\\r\\n\\r\\n%%s' '%s'\nexec sleep 60\n", len(body), body))

	err := a.DeleteSession(context.Background(), adapter.Subject{Namespace: "copilot", Value: "example-id"})
	log.SetOutput(oldLog)
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "Copilot is still using this conversation." || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("delete returned %v, want the operator's in-use error with the native diagnostic", err)
	}
	if !strings.Contains(hostLog.String(), refusal) {
		t.Fatalf("host log = %q, want native refusal", hostLog.String())
	}
	checkDeleteProcessReaped(t, a.Project)
}

func TestDeleteSessionOtherFailures(t *testing.T) {
	const refusal = `{"jsonrpc":"2.0","id":1,"result":{"success":false,"error":"Cannot delete session example-id: lock file not found."}}`
	const missingOtherSession = `{"jsonrpc":"2.0","id":1,"result":{"success":false,"error":"Session file not found for other-id"}}`
	const rpcError = `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}`
	for _, tc := range []struct {
		name   string
		body   string
		script string
		want   string
	}{
		{name: "native failure", body: refusal, want: "lock file not found"},
		{name: "different session missing", body: missingOtherSession, want: "Session file not found for other-id"},
		{name: "RPC error", body: rpcError, want: "Method not found"},
		{name: "early exit", script: "exit 42\n", want: "exit status 42"},
		{name: "signaled exit", script: "kill -TERM $$\n", want: "signal: terminated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := tc.script
			if tc.body != "" {
				script = fmt.Sprintf("printf 'Content-Length: %d\\r\\n\\r\\n%%s' '%s'\nexec sleep 60\n", len(tc.body), tc.body)
			}
			a := fakeDeleteAdapter(t, script)
			err := a.DeleteSession(context.Background(), adapter.Subject{Namespace: "copilot", Value: "example-id"})
			var action *adapter.UserActionError
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.As(err, &action) {
				t.Fatalf("delete returned %v, want a failure with %q in the diagnostic", err, tc.want)
			}
			checkDeleteProcessReaped(t, a.Project)
		})
	}
}

func TestDeleteSessionProcessBound(t *testing.T) {
	a := fakeDeleteAdapter(t, "exec sleep 60\n")
	started := time.Now()
	err := a.DeleteSession(context.Background(), adapter.Subject{Namespace: "copilot", Value: "example-id"})
	if elapsed := time.Since(started); !errors.Is(err, context.DeadlineExceeded) || elapsed < 15*time.Second || elapsed > 18*time.Second {
		t.Fatalf("delete after %v returned %v, want a 15s deadline", elapsed, err)
	}
	checkDeleteProcessReaped(t, a.Project)
}

func fakeDeleteAdapter(t *testing.T, response string) *Adapter {
	t.Helper()
	project := t.TempDir()
	binary := filepath.Join(project, "fake-copilot")
	script := `#!/bin/sh
set -eu
test "$#" = 4
test "$1" = --no-auto-update
test "$2" = --sync-session=off
test "$3" = --headless
test "$4" = --stdio
test "$(pwd -P)" = "$(dirname "$0")"
printf '%s' "$$" > delete.pid
read -r header
read -r blank
cr=$(printf '\r')
test "$blank" = "$cr"
len=$(printf '%s' "${header#Content-Length: }" | tr -d '\r')
body=$(dd bs=1 count="$len" status=none)
test "$body" = '{"jsonrpc":"2.0","id":1,"method":"session.delete","params":{"sessionId":"example-id"}}'
`
	if err := os.WriteFile(binary, []byte(script+response), 0700); err != nil {
		t.Fatal(err)
	}
	return &Adapter{Executable: binary, Project: project}
}

func checkDeleteProcessReaped(t *testing.T, project string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(project, "delete.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("temporary Copilot process %d was not reaped: %v", pid, err)
	}
}
