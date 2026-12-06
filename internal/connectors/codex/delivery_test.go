package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestNativeQueueOutcomeBoundaries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue fixture is an executable POSIX shell script")
	}
	root := t.TempDir()
	subject := testThreadID
	writeQueueScript := func(name, script string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}

	success := writeQueueScript("success", `printf 'Queued message submission-123 for thread %s.\n' "$3"`)
	outcome := runNativeQueue(context.Background(), success, subject, "hello")
	if outcome.state != "succeeded" || outcome.submissionID != "submission-123" {
		t.Fatalf("success outcome = %+v", outcome)
	}

	for name, script := range map[string]string{
		"nonzero":   `exit 7`,
		"malformed": `printf 'accepted maybe\n'`,
		"oversized": `head -c 9000 /dev/zero | tr '\000' x`,
	} {
		t.Run(name, func(t *testing.T) {
			binary := writeQueueScript(name, script)
			result := runNativeQueue(context.Background(), binary, subject, "hello")
			if result.state != "failed" || result.submissionID != "" {
				t.Fatalf("outcome = %+v", result)
			}
		})
	}

	missing := runNativeQueue(context.Background(), filepath.Join(root, "missing"), subject, "hello")
	if missing.state != "failed" || missing.code != "native_not_started" {
		t.Fatalf("missing outcome = %+v", missing)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := runNativeQueue(cancelledCtx, success, subject, "hello")
	if cancelled.state != "failed" && cancelled.state != "outcome_unknown" {
		t.Fatalf("cancelled outcome = %+v", cancelled)
	}
}

func TestQueueReceiptParserRequiresAnIDOnItsOwnLine(t *testing.T) {
	for _, output := range []string{
		"Queued message sub_123", "notice\nQueued message sub_123\n", "Queued message sub_123 for thread other.\n",
	} {
		if id, ok := parseQueueSuccess(output, testThreadID); !ok || id != "sub_123" {
			t.Fatalf("receipt %q = %q %v", output, id, ok)
		}
	}
	for _, output := range []string{"Queued message \n", "warning Queued message sub_123\n", "Queued message\n"} {
		if _, ok := parseQueueSuccess(output, testThreadID); ok {
			t.Fatalf("invalid receipt accepted: %q", output)
		}
	}
}

// TestRenderQueueMessageAndArguments retired with full-content push.
// The mailbox wake tests pin summary-only native arguments instead.

func TestNativeQueueCancellationAfterStartIsUnknown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue fixture is an executable POSIX shell script")
	}
	root := t.TempDir()
	path := filepath.Join(root, "wait")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	outcome := runNativeQueue(ctx, path, testThreadID, "hello")
	if outcome.state != "outcome_unknown" {
		t.Fatalf("cancelled started process outcome = %+v", outcome)
	}
}
