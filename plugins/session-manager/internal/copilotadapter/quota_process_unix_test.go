//go:build !windows

// The SDK peer fixture uses POSIX shell and signals.

package copilotadapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestQuotaProcessAnswerAndTimeoutAreReaped(t *testing.T) {
	const result = `{"jsonrpc":"2.0","id":1,"result":{"quotaSnapshots":{}}}`
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprintf("timeout=%t", timeout), func(t *testing.T) {
			project := t.TempDir()
			binary := filepath.Join(project, "fake-copilot")
			script := `#!/bin/sh
set -eu
test "$*" = "--server --stdio"
printf '%s' "$$" > quota.pid
read -r header
read -r blank
len=$(printf '%s' "${header#Content-Length: }" | tr -d '\r')
body=$(dd bs=1 count="$len" status=none)
test "$body" = '{"jsonrpc":"2.0","id":1,"method":"account.getQuota","params":{}}'
touch quota.requested
`
			bound := 5 * time.Second
			if timeout {
				bound = 500 * time.Millisecond
			} else {
				script += fmt.Sprintf("printf 'Content-Length: %d\\r\\n\\r\\n%%s' '%s'\n", len(result), result)
			}
			script += "exec sleep 30\n"
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), bound)
			defer cancel()
			windows, err := readQuota(ctx, binary, project)
			if elapsed := time.Since(started); !timeout && elapsed >= 2*time.Second {
				t.Fatalf("answered quota process took %v to reap, want under 2s", elapsed)
			}
			if timeout && !errors.Is(err, context.DeadlineExceeded) || !timeout && (err != nil || len(windows) != 0) {
				t.Fatalf("windows=%+v error=%v", windows, err)
			}
			if _, err := os.Stat(filepath.Join(project, "quota.requested")); err != nil {
				t.Fatal("fake server did not receive its quota request in the project root", err)
			}
			raw, err := os.ReadFile(filepath.Join(project, "quota.pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("quota process %d was not reaped: %v", pid, err)
			}
		})
	}
}
