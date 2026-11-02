//go:build acceptance && p4a2seam

package followup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// LOAD-1, P2 D6/A8: real routes serialize complete writes/reloads, and the
// actual delivery actor refreshes without invoking its model-free native port.
func TestIntegrationLOAD1ConcurrentAndConsumers(t *testing.T) {
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "low_delay_ms", "3000"))
	f.up()
	op := f.operator()
	online := newConnectorRoom(t, f)
	offlineSubject := "123e4567-e89b-12d3-a456-426614174088"
	offline := newConnectorRoomAs(t, f, offlineSubject)
	if err := offline.room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	ledger := f.openLedger(op, f.through(op))
	for round := 0; round < 10; round++ {
		rev, _ := f.configAs(op)
		normal, low := 2100+int64(round), 4100+int64(round)
		hand := settingsJSON("normal_delay_ms", strconv.FormatInt(normal, 10), "low_delay_ms", strconv.FormatInt(low, 10))
		f.writeCfg("settings.json", hand)
		start := make(chan struct{})
		reloaded, written := make(chan apiResult, 1), make(chan apiResult, 1)
		go func() { <-start; reloaded <- f.do(http.MethodPost, "/v1/config:reload", op, nil) }()
		go func() {
			<-start
			written <- f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": rev, "values": map[string]any{"normal_delay_ms": 3100, "low_delay_ms": 5100}})
		}()
		close(start)
		r, w := <-reloaded, <-written
		if r.Status != 200 || w.Status != 409 || (w.errorMessage() != "The configuration files were edited. Run teamup config reload first." && w.errorMessage() != "The configuration changed. Reload it and try again.") {
			t.Fatalf("complete serialized reload/write order: reload=%d %s write=%d %s", r.Status, r.Body, w.Status, w.Body)
		}
		if got := f.readCfg("settings.json"); got != hand {
			t.Fatalf("refused writer changed hand bytes: %s", got)
		}
		_, got := f.configAs(op)
		if got != normal {
			t.Fatalf("serialized reload result=%d want%d", got, normal)
		}
		f.waitFor(5*time.Second, func() bool {
			s, e := online.room.PresentationSettings(context.Background())
			return e == nil && s.NormalDelayMS == normal && s.LowDelayMS == low
		}, "connected consumer applies complete reloaded pair within A8 five seconds")
	}
	// The current revision is read afresh for each write; rapid changes may
	// coalesce at the consumer, but its final snapshot must be the latest pair.
	for i := 0; i < 20; i++ {
		rev, _ := f.configAs(op)
		r := f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": rev, "values": map[string]any{"normal_delay_ms": 6000 + i, "low_delay_ms": 8000 + i}})
		if r.Status != 200 {
			t.Fatalf("rapid write%d: %d %s", i, r.Status, r.Body)
		}
	}
	f.waitFor(5*time.Second, func() bool {
		s, e := online.room.PresentationSettings(context.Background())
		return e == nil && s.NormalDelayMS == 6019 && s.LowDelayMS == 8019
	}, "rapid writes converge to latest complete pair within A8 five seconds")
	reconnected := newConnectorRoomAs(t, f, offlineSubject)
	s, err := reconnected.room.PresentationSettings(context.Background())
	if err != nil || s.NormalDelayMS != 6019 || s.LowDelayMS != 8019 {
		t.Fatalf("offline bootstrap is not current: %+v %v", s, err)
	}
	if len(memberEventRevisions(ledger)) == 0 {
		t.Fatal("no config.changed reached the real stream")
	}
	time.Sleep(20 * time.Second)
	for name, app := range map[string]*standIn{"online": online.app, "offline": offline.app, "reconnected": reconnected.app} {
		if n := app.count(); n != 0 {
			t.Errorf("configuration started native model port %s %d times", name, n)
		}
	}
	t.Log("LOAD-1: ten concurrent reload/write orders; twenty rapid writes; latest online/offline pairs; zero model submissions over20s")
}

// load1Request permits a transport refusal caused by the deliberate core kill.
// It never calls testing.Fatal from its request goroutine.
func load1Request(f *fixture, socket, method, path, op string, body any) <-chan error {
	done := make(chan error, 1)
	go func() {
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				done <- err
				return
			}
		}
		r, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
		if err != nil {
			done <- err
			return
		}
		r.Header.Set("Authorization", "TeamupSession "+op)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", fmt.Sprintf("load1-%d", time.Now().UnixNano()))
		transport := f.transport(socket)
		defer transport.CloseIdleConnections()
		response, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(r)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			err = fmt.Errorf("request completed before kill: HTTP%d", response.StatusCode)
		}
		done <- err
	}()
	return done
}

func load1KillCore(t *testing.T, f *fixture) {
	t.Helper()
	var status struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(status.PID), "exe"))
	if err != nil || status.PID <= 0 || exe != f.selectedCore() {
		t.Fatalf("not this fixture's core: pid%d exe%q err%v", status.PID, exe, err)
	}
	if err := syscall.Kill(status.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	t.Logf("killed owned selected core PID%d during held file syscall", status.PID)
}

// No product hooks or product edits: delay only the named config file's
// syscall through a tracer that parents this fixture's core. The trace records
// path/syscall metadata, never request or credential bytes.
func load1TracedRoom(t *testing.T, f *fixture, inject string) (string, func()) {
	t.Helper()
	tracer := os.Getenv("FU_LOAD1_STRACE")
	if !filepath.IsAbs(tracer) {
		t.Fatal("fixture precondition: FU_LOAD1_STRACE must name the owned tracer")
	}
	trace := filepath.Join(f.root, "config-syscalls.log")
	out, err := os.Create(filepath.Join(f.root, "tracer.log"))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-f", "-ttt", "-s", "512", "-P", f.cfgPath("settings.json"), "-e", "signal=none", "-e", "trace=openat,rename,renameat,renameat2", "-e", inject, "-o", trace, f.executable(), "server", "up", "-d"}
	cmd := exec.Command(tracer, args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = f.project, f.env, out, out
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var once sync.Once
	stop := func() { once.Do(func() { _ = cmd.Process.Kill(); <-done; _ = out.Close() }) }
	t.Cleanup(stop)
	f.waitFor(actionTimeout, func() bool { return f.socket() != "" }, "traced scratch core ready")
	return trace, stop
}

func TestIntegrationLOAD1CrashDuringWrite(t *testing.T) {
	for _, phase := range []string{"before_rename", "after_rename"} {
		t.Run(phase, func(t *testing.T) {
			f := newFixture(t)
			old := settingsJSON("normal_delay_ms", "1000", "low_delay_ms", "3000")
			f.writeCfg("settings.json", old)
			delay := "delay_enter=5s"
			if phase == "after_rename" {
				delay = "delay_exit=5s"
			}
			trace, stop := load1TracedRoom(t, f, "inject=rename,renameat,renameat2:"+delay)
			op := f.operator()
			rev, _ := f.configAs(op)
			socket := f.socket()
			prior, _ := os.ReadFile(trace)
			done := load1Request(f, socket, http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": rev, "values": map[string]any{"normal_delay_ms": 6000, "low_delay_ms": 8000}})
			var staged []byte
			f.waitFor(3*time.Second, func() bool {
				data, _ := os.ReadFile(trace)
				if len(data) <= len(prior) {
					return false
				}
				m := regexp.MustCompile(`rename(?:at2?)?\((?:AT_FDCWD, )?"([^"]+)", (?:AT_FDCWD, )?"[^"]+settings.json"`).FindStringSubmatch(string(data[len(prior):]))
				if m == nil {
					return false
				}
				if phase == "before_rename" {
					staged, _ = os.ReadFile(m[1])
				} else {
					staged, _ = os.ReadFile(f.cfgPath("settings.json"))
				}
				var values map[string]int64
				return json.Unmarshal(staged, &values) == nil && values["normal_delay_ms"] == 6000 && values["low_delay_ms"] == 8000
			}, "write held at selected rename boundary with complete candidate bytes")
			select {
			case e := <-done:
				t.Fatalf("write was not in flight at kill boundary: %v", e)
			default:
			}
			load1KillCore(t, f)
			if e := <-done; e == nil || strings.Contains(e.Error(), "request completed before kill") {
				t.Fatalf("kill did not interrupt write: %v", e)
			}
			stop()
			got := []byte(f.readCfg("settings.json"))
			if !bytes.Equal(got, []byte(old)) && !bytes.Equal(got, staged) {
				t.Fatalf("torn file after crash: %s", got)
			}
			want := int64(1000)
			if bytes.Equal(got, staged) {
				want = 6000
			}
			if err := os.WriteFile(filepath.Join(f.root, "staged-settings.json"), staged, 0600); err != nil {
				t.Fatal(err)
			}
			f.up()
			_, running := f.configAs(f.operator())
			if running != want {
				t.Fatalf("restart reports %d, disk's complete state is %d", running, want)
			}
			t.Logf("LOAD-1: %s interrupted request; disk wholly old/new; restarted running normal=%d", phase, running)
		})
	}
}

func TestIntegrationLOAD1CrashDuringReload(t *testing.T) {
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "low_delay_ms", "3000"))
	trace, stop := load1TracedRoom(t, f, "inject=openat:delay_enter=2s")
	op := f.operator()
	_, running := f.configAs(op)
	if running != 1000 {
		t.Fatal(running)
	}
	hand := settingsJSON("normal_delay_ms", "6000", "low_delay_ms", "8000")
	f.writeCfg("settings.json", hand)
	socket := f.socket()
	prior, _ := os.ReadFile(trace)
	done := load1Request(f, socket, http.MethodPost, "/v1/config:reload", op, nil)
	f.waitFor(time.Second, func() bool {
		data, _ := os.ReadFile(trace)
		return len(data) > len(prior) && strings.Contains(string(data[len(prior):]), "openat(") && strings.Contains(string(data[len(prior):]), "settings.json")
	}, "reload in flight opening exact settings file")
	select {
	case e := <-done:
		t.Fatalf("reload completed before crash boundary: %v", e)
	default:
	}
	load1KillCore(t, f)
	if e := <-done; e == nil || strings.Contains(e.Error(), "request completed before kill") {
		t.Fatalf("kill did not interrupt reload: %v", e)
	}
	stop()
	if got := f.readCfg("settings.json"); got != hand {
		t.Fatalf("reload crash changed hand bytes: %s", got)
	}
	f.up()
	_, running = f.configAs(f.operator())
	if running != 6000 {
		t.Fatalf("restart did not load complete hand-written state: %d", running)
	}
	t.Log("LOAD-1: killed during delayed settings open; hand bytes preserved; restart reports new state")
}

// P2 D6 explicitly allows an edit made after the digest check to be replaced
// by the complete route write. Neither result may leave a partial file or a
// mixed running state. The other LOAD-1 arm checks pre-check edits are refused.
func TestIntegrationLOAD1HandEditDuringWrite(t *testing.T) {
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000", "low_delay_ms", "3000"))
	trace, stop := load1TracedRoom(t, f, "inject=rename,renameat,renameat2:delay_enter=5s")
	defer stop()
	op := f.operator()
	rev, _ := f.configAs(op)
	prior, _ := os.ReadFile(trace)
	written := make(chan apiResult, 1)
	go func() {
		written <- f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": rev, "values": map[string]any{"normal_delay_ms": 6000, "low_delay_ms": 8000}})
	}()
	var staged []byte
	f.waitFor(3*time.Second, func() bool {
		data, _ := os.ReadFile(trace)
		if len(data) <= len(prior) {
			return false
		}
		m := regexp.MustCompile(`rename(?:at2?)?\((?:AT_FDCWD, )?"([^"]+)", (?:AT_FDCWD, )?"[^"]+settings.json"`).FindStringSubmatch(string(data[len(prior):]))
		if m == nil {
			return false
		}
		staged, _ = os.ReadFile(m[1])
		var values map[string]int64
		return json.Unmarshal(staged, &values) == nil && values["normal_delay_ms"] == 6000 && values["low_delay_ms"] == 8000
	}, "whole route file staged and rename held after digest check")
	select {
	case r := <-written:
		t.Fatalf("route write completed before hand edit: %d %s", r.Status, r.Body)
	default:
	}
	hand := settingsJSON("normal_delay_ms", "9000", "low_delay_ms", "11000")
	f.writeCfg("settings.json", hand)
	r := <-written
	got := f.readCfg("settings.json")
	want := int64(6000)
	switch r.Status {
	case http.StatusOK:
		if got != string(staged) {
			t.Fatalf("successful write is not complete staged bytes: %s", got)
		}
	case http.StatusConflict:
		want = 1000
		if r.errorMessage() != "The configuration files were edited. Run teamup config reload first." || got != hand {
			t.Fatalf("refusal lost hand edit: %s %s", r.Body, got)
		}
	default:
		t.Fatalf("hand-edit/write result: %d %s", r.Status, r.Body)
	}
	_, running := f.configAs(op)
	if running != want {
		t.Fatalf("running state %d does not match serialized result %d", running, want)
	}
	t.Logf("LOAD-1: hand edit during held write, HTTP%d, complete file and running normal=%d", r.Status, running)
}
