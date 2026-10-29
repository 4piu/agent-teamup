//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCodexNormalWakeAfterAcknowledgedHeldHintBlackBox was withdrawn for
// P4c-own (system/connector.md §4 and §4.1, dev-notes 441fe03): it held busy
// mail out of the native queue and expected a content-free wake, both retired.
// Its kept properties (mail read and acknowledged before its landing never
// reaches codex; the next message is still handed over once; server.log holds
// no message body) are TestP4cOwnReadAheadNeverLands (tag p4cown).

type codexWakeTraceBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (trace *codexWakeTraceBuffer) Write(data []byte) (int, error) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.buffer.Write(data)
}

func (trace *codexWakeTraceBuffer) snapshot() string {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.buffer.String()
}

func (trace *codexWakeTraceBuffer) wait(t *testing.T, stage string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, line := range strings.Split(trace.snapshot(), "\n") {
			var record struct{ Component, Stage string }
			if json.Unmarshal([]byte(line), &record) == nil && record.Component == "codex" && record.Stage == stage {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s trace; stderr:\n%s", stage, trace.snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
