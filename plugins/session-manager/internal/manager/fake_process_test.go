package manager

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func eraseFixtureProcessRecord(t *testing.T, m *NativeManager, bindingID string) {
	t.Helper()
	db, err := sql.Open("sqlite", fixtureStatePath(m))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM native_processes WHERE binding_id = ?", bindingID); err != nil {
		t.Fatal(err)
	}
}

// Each in-process controller has a distinct test-owned /proc record. Closing
// the fake removes that exact record; a nil Close alone is not exit evidence.
type fakeProcess struct {
	pid               int
	afterProcessClose func()
}

func testRegisteredBinding(runtime ...any) RegisteredBinding {
	var target any
	if len(runtime) > 0 {
		target = runtime[0]
	}
	return RegisteredBinding{bindingID: "bnd_test_only", lifetime: &launchLifetime{}, scope: &registeredBindingScope{bindingID: "bnd_test_only", runtime: target}}
}

func (p *fakeProcess) ProcessID() int { return p.pid }
func (p *fakeProcess) processClosed() {
	if p.afterProcessClose != nil {
		p.afterProcessClose()
	}
}
func (p *fakeProcess) fixtureProcess() *fakeProcess { return p }

func fakeProcessLauncher(t *testing.T, m *NativeManager) func(any) {
	t.Helper()
	var next atomic.Int64
	next.Store(400)
	return func(value any) {
		p := value.(interface{ fixtureProcess() *fakeProcess }).fixtureProcess()
		pid := int(next.Add(1))
		p.pid = pid
		path := filepath.Join(m.processObserver.ProcRoot, fmt.Sprint(pid))
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		fields := make([]string, 20)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0], fields[2], fields[19] = "S", fmt.Sprint(pid), fmt.Sprint(900+pid)
		if err := os.WriteFile(filepath.Join(path, "stat"), []byte(fmt.Sprintf("%d (fixture) %s", pid, strings.Join(fields, " "))), 0600); err != nil {
			t.Fatal(err)
		}
		p.afterProcessClose = func() { _ = os.Remove(filepath.Join(path, "stat")) }
	}
}
