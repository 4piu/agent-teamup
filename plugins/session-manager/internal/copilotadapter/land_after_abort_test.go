package copilotadapter

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// TestCopilotAdmitsLandAfterAbort exercises Land -> AbortTurn ->
// Idle -> Land at once. It drives the real acp.Controller through the helper
// child (held prompt, cancelled on session/cancel), so the cancel writer, the
// reader and the successor admission fence are all the product's own.
// COPILOT_LAND_AFTER_ABORT_CYCLES bounds the cycles (default 200). The first refusal dumps every
// goroutine and the cycle number to COPILOT_LAND_AFTER_ABORT_TRACE (or the test log).
func TestCopilotAdmitsLandAfterAbort(t *testing.T) {
	if os.Getenv("COPILOT_LAND_AFTER_ABORT_CYCLES") == "" {
		t.Skip("COPILOT_LAND_AFTER_ABORT_CYCLES not set")
	}
	cycles, err := strconv.Atoi(os.Getenv("COPILOT_LAND_AFTER_ABORT_CYCLES"))
	if err != nil || cycles < 1 {
		t.Fatalf("COPILOT_LAND_AFTER_ABORT_CYCLES=%q", os.Getenv("COPILOT_LAND_AFTER_ABORT_CYCLES"))
	}
	project := t.TempDir()
	bin := filepath.Join(project, ".teamup/programs/core/teamup-core")
	if err := os.MkdirAll(filepath.Dir(bin), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntrap 'exit 0' TERM\nprintf '%s\\n' '{\"url\":\"http://127.0.0.1:12345/mcp\"}'\nwhile :; do sleep 0.1; done\n"), 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(project, "acp.jsonl")
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, true, log)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(ctx, adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	// The helper log only grows; count new prompts from the last offset so a
	// long run does not turn quadratic.
	var offset int64
	var seen int
	prompts := func() int {
		f, err := os.Open(log)
		if err != nil {
			return seen
		}
		defer f.Close()
		if _, err := f.Seek(offset, 0); err != nil {
			return seen
		}
		data, _ := io.ReadAll(f)
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			offset += int64(i + 1)
			seen += bytes.Count(data[:i+1], []byte(`"method":"session/prompt"`))
		}
		return seen
	}
	for i := 1; i <= cycles; i++ {
		if err := a.Land(ctx, "r", fmt.Sprint("turn ", i)); err != nil {
			buf := make([]byte, 1<<20)
			buf = buf[:runtime.Stack(buf, true)]
			trace := fmt.Sprintf("FIRST REFUSAL at cycle %d: %v\n\n%s", i, err, buf)
			if path := os.Getenv("COPILOT_LAND_AFTER_ABORT_TRACE"); path != "" {
				_ = os.WriteFile(path, []byte(trace), 0600)
			}
			t.Fatalf("Land refused at cycle %d: %v", i, err)
		}
		takeEvent(t, events, adapter.Busy)
		deadline := time.Now().Add(5 * time.Second)
		for prompts() < i {
			if time.Now().After(deadline) {
				t.Fatalf("prompt %d not submitted", i)
			}
			time.Sleep(200 * time.Microsecond)
		}
		if err := a.AbortTurn(ctx, subject); err != nil {
			t.Fatalf("abort cycle %d: %v", i, err)
		}
		takeEvent(t, events, adapter.Idle)
	}
}
