package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func ownQueueScript(t *testing.T, body string) string {
	if runtime.GOOS == "windows" {
		t.Skip("the queue fixture and exec error oracle use POSIX shell scripts and errno")
	}
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCodexOwnDeliveryQueueContractOutcomes(t *testing.T) {
	for _, tc := range []struct{ name, body, state, diagnostic string }{
		{"accepted amid output", `printf 'notice\nQueued message receipt-1\nmore output\n'`, "succeeded", ""},
		{"refused exit", `printf 'queue unavailable\nsecond line\n' >&2; exit 7`, "failed", "Codex didn't accept the mail: queue unavailable."},
		{"refused receipt", `printf 'not queued\n'; printf 'no receipt\nprivate detail\n' >&2`, "failed", "Codex didn't confirm the mail was queued."},
		{"empty id", `printf 'Queued message \n'; printf 'missing id\n' >&2`, "failed", "Codex didn't confirm the mail was queued."},
		{"refused without stderr", `exit 23`, "failed", "Codex didn't accept the mail (exit 23)."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runNativeQueue(context.Background(), ownQueueScript(t, tc.body), testThreadID, "mail")
			if got.state != tc.state || (tc.diagnostic != "" && got.summary != tc.diagnostic) {
				t.Fatalf("outcome = %+v, want %s %q", got, tc.state, tc.diagnostic)
			}
		})
	}
}

func TestCodexOwnDeliveryQueueTimeoutDiagnostic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	got := runNativeQueue(ctx, ownQueueScript(t, "exec sleep 30"), testThreadID, "mail")
	if got.state != "outcome_unknown" || got.summary != "Codex didn't answer within 30 s; the mail will be handed over again." {
		t.Fatalf("timeout = %+v", got)
	}
}

func TestCodexOwnDeliveryQueueOutputBuffersAreBounded(t *testing.T) {
	t.Run("stdout", func(t *testing.T) {
		body := `head -c 65536 /dev/zero | tr '\000' x
printf '\nQueued message beyond-limit\n'`
		got := runNativeQueue(context.Background(), ownQueueScript(t, body), testThreadID, "mail")
		if got.state != "failed" || got.summary != "Codex didn't confirm the mail was queued." {
			t.Fatalf("receipt beyond stdout bound = %+v", got)
		}
	})
	t.Run("stderr", func(t *testing.T) {
		body := `head -c 131072 /dev/zero | tr '\000' x >&2
exit 5`
		got := runNativeQueue(context.Background(), ownQueueScript(t, body), testThreadID, "mail")
		want := "Codex didn't accept the mail: " + strings.Repeat("x", 64<<10) + "."
		if got.state != "failed" || got.summary != want {
			t.Fatalf("stderr outcome = %s, diagnostic bytes = %d, want %d", got.state, len(got.summary), len(want))
		}
	})
}

func TestCodexOwnDeliveryQueueExecFailureIsRefusedWithDiagnostic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue fixture and exec error oracle use POSIX shell scripts and errno")
	}
	path := filepath.Join(t.TempDir(), "absent")
	got := runNativeQueue(context.Background(), path, testThreadID, "mail")
	if got.state != "failed" || !strings.HasPrefix(got.summary, "Codex couldn't be started: ") || !strings.Contains(got.summary, "no such file") || !strings.HasSuffix(got.summary, ".") {
		t.Fatalf("exec failure = %+v", got)
	}
	got = runNativeQueue(context.Background(), ownQueueScript(t, "exit 0"), testThreadID, strings.Repeat("x", 4<<20))
	if got.state != "failed" || !strings.HasPrefix(got.summary, "Codex couldn't be started: ") || !strings.Contains(got.summary, "argument list too long") {
		t.Fatalf("E2BIG = %+v", got)
	}
}

func TestCodexOwnDeliveryQueuePreservesNativeArgumentsAtCapacity(t *testing.T) {
	path := ownQueueScript(t, `[ "$#" = 5 ] && [ "$1" = queue ] && [ "$2" = --thread ] && [ "$3" = '`+testThreadID+`' ] && [ "$4" = --message ] || exit 9
[ "${#5}" = 131071 ] || exit 8
printf 'Queued message capacity-ok\n'`)
	got := runNativeQueue(context.Background(), path, testThreadID, strings.Repeat("x", 131071))
	if got.state != "succeeded" || got.submissionID != "capacity-ok" {
		t.Fatalf("capacity boundary = %+v", got)
	}
}

func TestCodexOwnDeliveryQueueTimeoutIsThirtySeconds(t *testing.T) {
	if queueCommandTimeout != 30*time.Second {
		t.Fatalf("queue timeout = %s", queueCommandTimeout)
	}
}

type ownStatusRoom struct{ *routerTestRoom }

func (*ownStatusRoom) RecentProblems() []string {
	return []string{"persistent warning", "2026-10-29T13:00:00.000Z newest problem", "2026-10-29T12:00:00.000Z older problem"}
}

func TestCodexOwnDeliveryStatusIncludesRecentProblems(t *testing.T) {
	room := &ownStatusRoom{newRouterTestRoom(testThreadID)}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	check := func(result *mcp.CallToolResult, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		text := codexMailboxText(t, result)
		if !strings.Contains(text, "Recent problems:\npersistent warning\n2026-10-29T13:00:00.000Z newest problem\n2026-10-29T12:00:00.000Z older problem") {
			t.Fatalf("status = %q", text)
		}
	}
	result, _, err := connector.status(context.Background(), routerRequest(testThreadID), statusInput{})
	check(result, err)
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return room, nil }, nil)
	routerTestCleanup(t, router)
	result, _, err = router.status(context.Background(), routerRequest(testThreadID), statusInput{})
	check(result, err)
}
