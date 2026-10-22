//go:build acceptance && waketrace_writer

package at141

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/waketrace"
)

// t11Record is one fixed-shape record. Its session ID may be kept (A8); its
// native thread ID must not be.
func t11Record(i int) waketrace.Record {
	return waketrace.Record{Component: "claude", Stage: "received", SessionID: "ses_tqtma677n04pddbc6xw7pprypc",
		NativeThread: "41000000-0000-4000-8000-000000000011", Generation: uint64(i), Kind: "priority",
		Reason: "admission", UnreadTotal: 1, UnreadPriority: 1}
}

// T-11 (AT-141 A4/A5): 10,000 records written through the real wake-log
// writer, from eight goroutines and a second process at once, keep each file
// within 1 MB and the member's total within 2 MB; every line stays one whole
// JSON record; no session handle or thread ID is kept; modes are 0700/0600;
// a symlink in place of the log is never written through.
func TestT11WakeLogStaysBounded(t *testing.T) {
	root := t.TempDir()
	const member = "mem_dpa3eh3j2avrz88k3671qexkz0"
	const total, goroutines, childShare = 10000, 8, 2000
	child := exec.Command(os.Args[0], "-test.run=^TestT11ChildWriter$", "-test.count=1")
	child.Env = append(os.Environ(), t11ChildEnv+"="+root, "AT141_T11_MEMBER="+member, "AT141_T11_N="+strconv.Itoa(childShare))
	childOutput := &strings.Builder{}
	child.Stdout, child.Stderr = childOutput, childOutput
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			writer, err := waketrace.NewWriter(root, member)
			if err != nil {
				errs <- err
				return
			}
			for i := g; i < total-childShare; i += goroutines {
				if err := writer.Append(t11Record(i)); err != nil {
					errs <- fmt.Errorf("append %d: %w", i, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	if err := child.Wait(); err != nil {
		t.Fatalf("second writer process: %v\n%s", err, childOutput)
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	directory := filepath.Join(root, ".teamup", "logs", "connectors")
	current := filepath.Join(directory, member+".wake.jsonl")
	if info, err := os.Lstat(directory); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("T-11: log directory mode %v, %v; want 0700", modeOf(info), err)
	}
	var sum int64
	lines, leaked := 0, 0
	for _, path := range []string{current, current + ".1"} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("T-11: %s: %v (rotation to .1 expected after 10,000 records)", filepath.Base(path), err)
		}
		if info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
			t.Errorf("T-11: %s mode %v; want a 0600 regular file", filepath.Base(path), info.Mode())
		}
		if info.Size() > 1<<20 {
			t.Errorf("T-11: %s is %d bytes; the cap is 1 MB", filepath.Base(path), info.Size())
		}
		sum += info.Size()
		data, _ := os.ReadFile(path)
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			lines++
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) != nil {
				t.Errorf("T-11: a line is not one whole JSON record (interleaved write?): %q", line)
				continue
			}
			if problem := wakeRecordProblem(record); problem != "" || strings.Contains(line, "41000000-0000-4000-8000") {
				if leaked == 0 {
					t.Errorf("T-11: a record %s or keeps the thread ID, for example: %q", problem, line)
				}
				leaked++
			}
		}
	}
	if sum > 2<<20 {
		t.Errorf("T-11: the member's log totals %d bytes; the cap is 2 MB", sum)
	}
	t.Logf("T-11: %d records written; %d lines kept in %d bytes across the file and .1; %d lines with a disallowed field, a credential-like value or the thread ID", total, lines, sum, leaked)
	// A symlink in place of the log is refused, never written through.
	other := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(current)
	if err := os.Symlink(other, current); err != nil {
		t.Fatal(err)
	}
	writer, err := waketrace.NewWriter(root, member)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Append(t11Record(0)); err == nil {
		t.Error("T-11: an append through a symlinked log file was accepted")
	}
	if data, _ := os.ReadFile(other); len(data) != 0 {
		t.Errorf("T-11: the writer wrote through the symlink: %q", data)
	}
}

// TestT11ChildWriter is T-11's second writer process; it runs only when
// T-11 starts it.
func TestT11ChildWriter(t *testing.T) {
	root := os.Getenv(t11ChildEnv)
	if root == "" {
		t.Skip("only run by T-11")
	}
	n, _ := strconv.Atoi(os.Getenv("AT141_T11_N"))
	writer, err := waketrace.NewWriter(root, os.Getenv("AT141_T11_MEMBER"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := writer.Append(t11Record(100000 + i)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}
