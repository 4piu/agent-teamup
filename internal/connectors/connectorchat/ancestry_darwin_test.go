package connectorchat

import (
	"os"
	"testing"
)

func TestProcessDescendsFromDarwin(t *testing.T) {
	process, parent := os.Getpid(), os.Getppid()
	if !ProcessDescendsFrom(process, parent) {
		t.Fatalf("process %d did not resolve to its parent %d", process, parent)
	}
	if ProcessDescendsFrom(parent, process) {
		t.Fatalf("parent %d resolved to its child %d", parent, process)
	}
}
