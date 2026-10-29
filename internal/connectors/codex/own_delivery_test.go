package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func ownQueueScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestP4cOwnQueueContractOutcomes(t *testing.T) {
	for _, tc := range []struct{ name, body, state, diagnostic string }{
		{"accepted amid output", `printf 'notice\nQueued message receipt-1\nmore output\n'`, "succeeded", ""},
		{"refused exit", `printf 'queue unavailable\nsecond line\n' >&2; exit 7`, "failed", "Codex didn't accept the mail: queue unavailable."},
		{"refused receipt", `printf 'not queued\n'; printf 'no receipt\nprivate detail\n' >&2`, "failed", "Codex didn't confirm the mail was queued."},
		{"empty id", `printf 'Queued message \n'; printf 'missing id\n' >&2`, "failed", "Codex didn't confirm the mail was queued."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runNativeQueue(context.Background(), ownQueueScript(t, tc.body), testThreadID, "mail")
			if got.state != tc.state || (tc.diagnostic != "" && got.summary != tc.diagnostic) {
				t.Fatalf("outcome = %+v, want %s %q", got, tc.state, tc.diagnostic)
			}
		})
	}
}

func TestP4cOwnQueueExecFailureIsRefusedWithDiagnostic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	got := runNativeQueue(context.Background(), path, testThreadID, "mail")
	if got.state != "failed" || !strings.HasPrefix(got.summary, "Codex couldn't be started: ") || !strings.Contains(got.summary, "no such file") || !strings.HasSuffix(got.summary, ".") {
		t.Fatalf("exec failure = %+v", got)
	}
	got = runNativeQueue(context.Background(), ownQueueScript(t, "exit 0"), testThreadID, strings.Repeat("x", 131072))
	if got.state != "failed" || !strings.HasPrefix(got.summary, "Codex couldn't be started: ") || !strings.Contains(got.summary, "argument list too long") {
		t.Fatalf("E2BIG = %+v", got)
	}
}

func TestP4cOwnQueuePreservesNativeArgumentsAtCapacity(t *testing.T) {
	path := ownQueueScript(t, `[ "$#" = 5 ] && [ "$1" = queue ] && [ "$2" = --thread ] && [ "$3" = '`+testThreadID+`' ] && [ "$4" = --message ] || exit 9
[ "${#5}" = 131071 ] || exit 8
printf 'Queued message capacity-ok\n'`)
	got := runNativeQueue(context.Background(), path, testThreadID, strings.Repeat("x", 131071))
	if got.state != "succeeded" || got.submissionID != "capacity-ok" {
		t.Fatalf("capacity boundary = %+v", got)
	}
}

func TestP4cOwnQueueTimeoutIsThirtySeconds(t *testing.T) {
	if queueCommandTimeout != 30*time.Second {
		t.Fatalf("queue timeout = %s", queueCommandTimeout)
	}
}

type ownStatusRoom struct{ *routerTestRoom }

func (*ownStatusRoom) RecentProblems() []string {
	return []string{"persistent warning", "2026-10-29T13:00:00.000Z newest problem", "2026-10-29T12:00:00.000Z older problem"}
}

func TestP4cOwnStatusIncludesRecentProblems(t *testing.T) {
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
