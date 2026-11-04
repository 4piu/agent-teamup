//go:build p4cown || p4eown || p4down

package main

import (
	"bytes"
	"sync"
)

// codexWakeTraceBuffer is a lock-guarded stderr capture for the own-session
// black-box rooms. P4f removed the wake tracing that first defined it; the
// rooms still capture the connector's stderr with it.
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
