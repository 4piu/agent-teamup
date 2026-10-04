package manager

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type localControlCleanupFixture struct {
	directory string
	endpoints []string
	close     func() error
	cancels   *atomic.Int32
}

func newLocalControlCleanupFixture(t *testing.T, adapter string) localControlCleanupFixture {
	t.Helper()
	cancels := new(atomic.Int32)
	var fixture localControlCleanupFixture
	if adapter == "codex" {
		plane, err := (&LocalCodexRuntime{}).OpenControl(testBinding)
		if err != nil {
			t.Fatal(err)
		}
		control := plane.(*localCodexControl)
		cancel := control.cancel
		control.cancel = func() { cancels.Add(1); cancel() }
		fixture = localControlCleanupFixture{
			directory: control.directory, endpoints: []string{control.DriverPath(), control.Lifecycle().Path()},
			close: control.Close, cancels: cancels,
		}
	} else {
		plane, err := NewLocalClaudeRuntime(nil).OpenControl(testBinding, "123e4567-e89b-12d3-a456-426614174000")
		if err != nil {
			t.Fatal(err)
		}
		control := plane.(*localClaudeControl)
		cancel := control.cancel
		control.cancel = func() { cancels.Add(1); cancel() }
		fixture = localControlCleanupFixture{
			directory: control.directory, endpoints: []string{control.DriverPath(), control.Lifecycle().Path()},
			close: control.Close, cancels: cancels,
		}
	}
	t.Cleanup(func() {
		_ = os.Remove(filepath.Join(fixture.directory, "owned-test-obstruction"))
		if err := fixture.close(); err != nil {
			t.Errorf("clean disposable %s control: %v", adapter, err)
		}
	})
	return fixture
}

func TestLocalControlCloseRetriesDirectoryCleanup(t *testing.T) {
	for _, adapter := range []string{"codex", "claude"} {
		t.Run(adapter, func(t *testing.T) {
			fixture := newLocalControlCleanupFixture(t, adapter)
			obstruction := filepath.Join(fixture.directory, "owned-test-obstruction")
			if err := os.WriteFile(obstruction, []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				err := fixture.close()
				var pathErr *os.PathError
				if !errors.As(err, &pathErr) || pathErr.Path != fixture.directory {
					t.Fatalf("directory obstruction did not produce a truthful cleanup error: %v", err)
				}
			}
			for _, endpoint := range fixture.endpoints {
				if _, err := os.Stat(endpoint); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("endpoint remains after failed directory cleanup: %q, %v", endpoint, err)
				}
			}
			if fixture.cancels.Load() != 1 {
				t.Fatal("retry repeated cancellation")
			}
			if err := os.Remove(obstruction); err != nil {
				t.Fatal(err)
			}
			if err := fixture.close(); err != nil {
				t.Fatalf("cleanup did not recover after obstruction was removed: %v", err)
			}
			if _, err := os.Stat(fixture.directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private directory remains after successful retry: %v", err)
			}
			if err := fixture.close(); err != nil || fixture.cancels.Load() != 1 {
				t.Fatalf("repeated successful close = %v, cancellation count = %d", err, fixture.cancels.Load())
			}
		})
	}
}

func TestLocalControlCloseConcurrentRetries(t *testing.T) {
	for _, adapter := range []string{"codex", "claude"} {
		t.Run(adapter, func(t *testing.T) {
			fixture := newLocalControlCleanupFixture(t, adapter)
			obstruction := filepath.Join(fixture.directory, "owned-test-obstruction")
			if err := os.WriteFile(obstruction, []byte("fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := fixture.close(); err == nil {
				t.Fatal("first close concealed directory cleanup failure")
			}
			if err := os.Remove(obstruction); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			results := make(chan error, 16)
			for range cap(results) {
				go func() { <-start; results <- fixture.close() }()
			}
			close(start)
			for range cap(results) {
				if err := <-results; err != nil {
					t.Errorf("concurrent retry returned stale cleanup error: %v", err)
				}
			}
			if _, err := os.Stat(fixture.directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("concurrent cleanup retained directory: %v", err)
			}
			if fixture.cancels.Load() != 1 {
				t.Fatalf("concurrent Close repeated cancellation %d times", fixture.cancels.Load())
			}
		})
	}
}
