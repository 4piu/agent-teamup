//go:build acceptance && linux

package at188

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPassiveSettingsRefuseUntrustedDescriptorWithoutSideEffects(t *testing.T) {
	r := newRoom(t)
	r.must("config", "set", "idle_timeout_ms", "25000")
	initial := r.inspect()
	if e := initial.entry("idle_timeout_ms"); !initial.Running || e.Saved != float64(25000) || e.Running == float64(25000) {
		t.Fatal("FIXTURE: distinct saved/running idle policies required to expose fallback")
	}
	var running struct {
		PID        int
		SocketPath string `json:"socket_path"`
	}
	decode(t, r.must("server", "status", "--json"), &running)
	directory := filepath.Join(r.path, ".teamup", "run")
	descriptorPath := filepath.Join(directory, "runtime.json")
	original, err := os.ReadFile(descriptorPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writeFixture(t, descriptorPath, original, 0600) })
	config, err := os.ReadFile(r.configPath())
	if err != nil {
		t.Fatal(err)
	}
	var descriptor map[string]any
	decode(t, string(original), &descriptor)
	wrongNonce := strings.Repeat("0", 32)
	if descriptor["instance_nonce"] == wrongNonce {
		wrongNonce = strings.Repeat("1", 32)
	}

	check := func(t *testing.T, nonce string) {
		t.Helper()
		descriptor["instance_nonce"] = nonce
		forged, err := json.Marshal(descriptor)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, descriptorPath, forged, 0600)
		defer writeFixture(t, descriptorPath, original, 0600)
		lock, err := os.OpenFile(filepath.Join(directory, "lifecycle.lock"), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatalf("FIXTURE: cannot hold lifecycle lock: %v", err)
		}
		defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		before, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		identity := make(map[string]os.FileInfo)
		var names []string
		for _, entry := range before {
			names = append(names, entry.Name())
			identity[entry.Name()], err = os.Lstat(filepath.Join(directory, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"config", "show", "--json"}, {"config", "show"}} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			cmd := exec.CommandContext(ctx, r.executable(), args...)
			cmd.Dir, cmd.Env = r.path, r.env
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			t.Logf("held-lock passive command=%q stdout=%q stderr=%q error=%v", args, stdout.String(), stderr.String(), err)
			deadlineErr := ctx.Err()
			cancel()
			var exit *exec.ExitError
			if deadlineErr != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("passive read must visibly refuse promptly without waiting for lifecycle lock: deadline=%v error=%v", deadlineErr, err)
			}
			// P2: `config show` has one failure form for an unreachable server:
			// nothing on stdout, a visible reason on stderr, and no value from
			// the saved files or the defaults.
			if stdout.Len() != 0 || strings.TrimSpace(stderr.String()) == "" {
				t.Fatalf("passive read hid unknown state behind successful saved/default output: stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
			for _, key := range roomFields {
				if strings.Contains(stderr.String(), key) {
					t.Fatalf("passive read printed a saved/default value (%s): %q", key, stderr.String())
				}
			}
			after, err := os.ReadDir(directory)
			if err != nil {
				t.Fatal(err)
			}
			var afterNames []string
			for _, entry := range after {
				afterNames = append(afterNames, entry.Name())
				info, err := os.Lstat(filepath.Join(directory, entry.Name()))
				if err != nil || identity[entry.Name()] == nil || !os.SameFile(identity[entry.Name()], info) {
					t.Fatalf("passive read replaced/created runtime entry %s: %v", entry.Name(), err)
				}
			}
			if !reflect.DeepEqual(names, afterNames) {
				t.Fatalf("passive read created/cleaned runtime files: before=%v after=%v", names, afterNames)
			}
			actual, err := os.ReadFile(descriptorPath)
			if err != nil || !bytes.Equal(actual, forged) {
				t.Fatalf("passive read rewrote/cleaned untrusted descriptor: %v", err)
			}
			actual, err = os.ReadFile(r.configPath())
			if err != nil || !bytes.Equal(actual, config) {
				t.Fatalf("passive read changed saved configuration: %v", err)
			}
		}
	}
	// Keep the original invalid-nonce class AND a schema-valid wrong identity;
	// neither is proof of absence, even though legacy Probe returns ErrNotRunning.
	t.Run("invalid-descriptor", func(t *testing.T) { check(t, "not-the-running-instance") })
	if t.Failed() {
		return
	}
	t.Run("forged-health-identity", func(t *testing.T) { check(t, wrongNonce) })
	if t.Failed() {
		return
	}
	if got := r.inspect(); !got.Running || !reflect.DeepEqual(got.values(), initial.values()) {
		t.Fatal("restored exact descriptor did not recover the original running snapshot")
	}
	r.must("server", "down")
	if err := syscall.Kill(running.PID, 0); err != syscall.ESRCH {
		t.Fatalf("FIXTURE: original child did not exit: %v", err)
	}
	t.Run("invalid-descriptor-does-not-activate", func(t *testing.T) {
		check(t, "not-the-running-instance")
		if connection, err := net.DialTimeout("unix", running.SocketPath, 250*time.Millisecond); err == nil {
			connection.Close()
			t.Fatal("passive unknown read activated a server at the stopped room endpoint")
		}
	})
}
