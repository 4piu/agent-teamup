package logrotate

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestConcurrentDescriptorsPreserveWholeLinesAcrossRotation(t *testing.T) {
	path := filepath.Join(privateTempDir(t), ".teamup", "logs", "member.log")
	policy := func() Policy { return Policy{256, 100} }
	var warnings bytes.Buffer
	a, b := New(path, policy, &warnings), New(path, policy, &warnings)
	var wg sync.WaitGroup
	for n, w := range []*Writer{a, b} {
		wg.Add(1)
		go func(n int, w *Writer) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				fmt.Fprintf(w, "writer-%d-line-%03d\n", n, i)
			}
		}(n, w)
	}
	wg.Wait()
	a.Close()
	b.Close()
	if warnings.Len() != 0 {
		t.Fatal(warnings.String())
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	seen := map[string]int{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(path), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > 256 {
			t.Fatal("file exceeded limit")
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			if line != "" {
				seen[line]++
			}
		}
	}
	for n := 0; n < 2; n++ {
		for i := 0; i < 100; i++ {
			key := fmt.Sprintf("writer-%d-line-%03d", n, i)
			if seen[key] != 1 {
				t.Fatalf("%s appears %d times", key, seen[key])
			}
		}
	}
	if len(seen) != 200 {
		t.Fatal("split or extra lines", seen)
	}
}

func TestOversizedLineAndLivePolicy(t *testing.T) {
	path := filepath.Join(privateTempDir(t), ".teamup", "logs", "server.log")
	p := Policy{10, 3}
	w := New(path, func() Policy { return p }, os.Stderr)
	defer w.Close()
	w.Write([]byte("one\n"))
	line := strings.Repeat("x", 20) + "\n"
	w.Write([]byte(line))
	if got, _ := os.ReadFile(path + ".1"); string(got) != line {
		t.Fatalf("oversize split: %q", got)
	}
	if got, _ := os.ReadFile(path); len(got) != 0 {
		t.Fatal("oversize not immediately rotated")
	}
	w.Write([]byte("aa\n"))
	p = Policy{2, 1}
	w.Write([]byte("b\n"))
	if _, err := os.Stat(path + ".2"); !os.IsNotExist(err) {
		t.Fatal("lowered keep not applied")
	}
	if got, _ := os.ReadFile(path + ".1"); string(got) != "aa\n" {
		t.Fatalf("lowered max: %q", got)
	}
}

func TestWriteFailureWarnsOnceAndRecovers(t *testing.T) {
	parent := filepath.Join(privateTempDir(t), ".teamup", "logs")
	if err := makeLogDirectory(parent); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "bad.log")
	os.Mkdir(path, 0700)
	var warnings bytes.Buffer
	w := New(path, nil, &warnings)
	defer w.Close()
	w.Write([]byte("lost1\n"))
	w.Write([]byte("lost2\n"))
	if strings.Count(warnings.String(), "Couldn't write") != 1 {
		t.Fatal(warnings.String())
	}
	os.Remove(path)
	w.Write([]byte("recovered\n"))
	if got, _ := os.ReadFile(path); string(got) != "recovered\n" {
		t.Fatalf("recovery: %q", got)
	}
}

func TestDismissalFencesAnAlreadyOpenWriter(t *testing.T) {
	root := privateTempDir(t)
	path := filepath.Join(root, ".teamup/logs/connectors/mem_example.log")
	var warnings bytes.Buffer
	w := New(path, func() Policy { return Policy{8, 3} }, &warnings)
	w.SetEnabled(func() bool { return MemberEnabled(root, "mem_example") })
	defer w.Close()
	w.Write([]byte("first\nsecond\n"))
	RemoveMember(root, "mem_example", &warnings)
	w.Write([]byte("late\n"))
	files, _ := os.ReadDir(filepath.Dir(path))
	if len(files) != 0 || warnings.Len() != 0 {
		t.Fatal(files, warnings.String())
	}
}

func TestRotationKeepsDirectStderrPanicAttached(t *testing.T) {
	path := filepath.Join(privateTempDir(t), ".teamup", "logs", "server.log")
	cmd := exec.Command(os.Args[0], "-test.run=^TestRotationStderrHelper$")
	cmd.Env = append(os.Environ(), "TEAMUP_ROTATION_HELPER="+path)
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected helper panic, output=%s", output)
	}
	var all strings.Builder
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		data, err := os.ReadFile(path + suffix)
		if err == nil {
			all.Write(data)
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if strings.Count(all.String(), "panic: direct-stderr-after-rotation") != 1 {
		t.Fatalf("panic lost or repeated: %s", all.String())
	}
}
func TestRotationStderrHelper(t *testing.T) {
	path := os.Getenv("TEAMUP_ROTATION_HELPER")
	if path == "" {
		return
	}
	w := New(path, func() Policy { return Policy{16, 3} }, os.Stderr)
	w.RedirectStderr()
	w.Write([]byte("before\n"))
	w.Write([]byte(strings.Repeat("x", 20) + "\n"))
	panic("direct-stderr-after-rotation")
}

func TestOutageWarningsFollowFileAcrossWriterReplacement(t *testing.T) {
	root := filepath.Join(privateTempDir(t), ".teamup", "logs")
	path := filepath.Join(root, "plugin.log")
	other := filepath.Join(root, "other.log")
	if err := makeLogDirectory(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(other, 0700); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	write := func(path string) {
		w := New(path, nil, &warnings)
		defer w.Close()
		w.Write([]byte("line\n"))
	}
	write(path)
	write(path)
	if strings.Count(warnings.String(), "Couldn't write ") != 1 {
		t.Fatalf("writer replacement repeated outage: %s", warnings.String())
	}
	write(other)
	if strings.Count(warnings.String(), "Couldn't write ") != 2 {
		t.Fatalf("second file lost first warning: %s", warnings.String())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	write(path)
	write(path)
	if strings.Count(warnings.String(), "Couldn't write ") != 3 {
		t.Fatalf("recovery didn't rearm exactly once: %s", warnings.String())
	}
}

func privateTempDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestStaleDescriptorReopensCurrentAfterAnotherWriterRotates(t *testing.T) {
	path := filepath.Join(privateTempDir(t), ".teamup", "logs", "shared.log")
	p := func() Policy { return Policy{16, 1} }
	a, b := New(path, p, os.Stderr), New(path, p, os.Stderr)
	defer a.Close()
	defer b.Close()
	a.Write([]byte("first\n"))
	b.Write([]byte("second-line\nthird-line\n"))
	a.Write([]byte("tail\n"))
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(got, []byte("tail\n")) {
		t.Fatalf("stale descriptor lost current tail: %q %v", got, err)
	}
	for _, suffix := range []string{"", ".1"} {
		info, err := os.Stat(path + suffix)
		if err != nil || info.Size() > 16 {
			t.Fatalf("kept file bound: %v %v", info, err)
		}
	}
}

func TestNoNewlineChunksBeforeClose(t *testing.T) {
	path := filepath.Join(privateTempDir(t), ".teamup", "logs", "plugin.log")
	w := New(path, func() Policy { return Policy{16, 1} }, os.Stderr)
	defer w.Close()
	w.Write([]byte(strings.Repeat("x", 48)))
	for _, suffix := range []string{"", ".1"} {
		info, err := os.Stat(path + suffix)
		if err != nil || info.Size() > 16 {
			t.Fatalf("unchunked stderr: %v %v", info, err)
		}
	}
}

func TestLogWriterWorksUnderSymlinkedHome(t *testing.T) {
	real := privateTempDir(t)
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, home); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	path := filepath.Join(home, ".teamup", "logs", "server.log")
	w := New(path, func() Policy { return Policy{1 << 20, 3} }, os.Stderr)
	defer w.Close()
	if _, err := w.Write([]byte("line\n")); err != nil {
		t.Fatalf("write under a symlinked home: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(real, ".teamup", "logs", "server.log"))
	if err != nil || string(got) != "line\n" {
		t.Fatalf("log = %q, %v", got, err)
	}
}
