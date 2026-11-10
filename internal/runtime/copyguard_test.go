//go:build linux

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func TestCopyguardLifecycleRoots(t *testing.T) {
	calls := map[string]func(context.Context, string) error{
		"Probe":          func(c context.Context, r string) error { _, e := Probe(c, r); return e },
		"InspectPassive": func(c context.Context, r string) error { _, _, e := InspectPassive(c, r); return e },
		"Ensure":         func(c context.Context, r string) error { _, e := Ensure(c, r); return e },
		"EnsureUse":      func(c context.Context, r string) error { _, e := EnsureUse(c, r); return e },
		"Up":             func(c context.Context, r string) error { _, e := Up(c, r, false); return e },
		"GetStatus":      func(c context.Context, r string) error { _, e := GetStatus(c, r); return e },
		"Down":           func(c context.Context, r string) error { _, e := Down(c, r, false); return e },
		"Force":          func(c context.Context, r string) error { _, e := Down(c, r, true); return e },
	}
	for _, relation := range []string{"same", "symlink", "copy", "moved"} {
		for name, call := range calls {
			t.Run(relation+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				root := t.TempDir()
				if _, err := Init(ctx, root); err != nil {
					t.Fatal(err)
				}
				resolved, err := resolveLifecycle(ctx, root)
				if err != nil {
					t.Fatal(err)
				}
				descriptor, err := localruntime.NewDescriptor(root, resolved.paths.ProjectID, resolved.paths.SocketPath, localruntime.StateReady)
				if err != nil {
					t.Fatal(err)
				}
				process := exec.Command("sleep", "60")
				if err := process.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
				descriptor.PID = process.Process.Pid
				descriptor.ProcessStartTicks, err = localruntime.ProcessStartTicks(descriptor.PID)
				if err != nil {
					t.Fatal(err)
				}
				caller := root
				switch relation {
				case "symlink":
					caller = filepath.Join(t.TempDir(), "link")
					if err := os.Symlink(root, caller); err != nil {
						t.Fatal(err)
					}
				case "copy":
					descriptor.ProjectRoot = t.TempDir()
					descriptor.ProjectRootDevice, descriptor.ProjectRootInode, err = localruntime.RootFileIdentity(descriptor.ProjectRoot)
				case "moved":
					descriptor.ProjectRoot = filepath.Join(t.TempDir(), "old-name") // same inode, distinct recorded name
				}
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(descriptor)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(resolved.paths.DescriptorPath, raw, 0600); err != nil {
					t.Fatal(err)
				}
				before, err := os.Stat(resolved.paths.DescriptorPath)
				if err != nil {
					t.Fatal(err)
				}
				var healthCalls, effects atomic.Int32
				listener, err := net.Listen("unix", descriptor.SocketPath)
				if err != nil {
					t.Fatal(err)
				}
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/health" {
						healthCalls.Add(1)
						_ = json.NewEncoder(w).Encode(healthDocument{ProtocolVersion: descriptor.ProtocolVersion, ProjectID: descriptor.ProjectID, InstanceNonce: descriptor.InstanceNonce, ProjectRoot: descriptor.ProjectRoot, ProjectRootDevice: descriptor.ProjectRootDevice, ProjectRootInode: descriptor.ProjectRootInode, State: "ready", ManualHold: true})
						return
					}
					effects.Add(1)
					if r.URL.Path == "/control/shutdown" {
						_ = process.Process.Kill()
						_ = process.Wait()
					}
					w.WriteHeader(http.StatusNoContent)
				})}
				done := make(chan struct{})
				go func() { defer close(done); _ = server.Serve(listener) }()
				t.Cleanup(func() { _ = server.Close(); <-done })
				err = call(ctx, caller)
				refusal := relation == "copy" || relation == "moved" && name != "Down" && name != "Force"
				if refusal {
					if errors.Is(err, ErrNotRunning) {
						t.Fatal("root refusal classified as not running")
					}
					want := "Another copy of this room is running from " + descriptor.ProjectRoot + ". Stop it there with teamup server down before using this copy."
					if relation == "moved" {
						want = "This room's folder was moved from " + descriptor.ProjectRoot + " while its server ran. Stop it with teamup server down, then use it again."
					}
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("error=%v, want %s", err, want)
					}
					after, e := os.Stat(resolved.paths.DescriptorPath)
					if e != nil {
						t.Fatal(e)
					}
					got, e := os.ReadFile(resolved.paths.DescriptorPath)
					if e != nil {
						t.Fatal(e)
					}
					if effects.Load() != 0 || healthCalls.Load() != 0 || !bytes.Equal(raw, got) || !before.ModTime().Equal(after.ModTime()) {
						t.Fatal("refusal performed IO or changed descriptor")
					}
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestCopyguardUnpublishedAndStaleEndpoints(t *testing.T) {
	for _, stale := range []bool{false, true} {
		for _, foreign := range []bool{false, true} {
			t.Run(fmt.Sprintf("stale=%v/foreign=%v", stale, foreign), func(t *testing.T) {
				ctx := context.Background()
				root := t.TempDir()
				if _, err := Init(ctx, root); err != nil {
					t.Fatal(err)
				}
				resolved, err := resolveLifecycle(ctx, root)
				if err != nil {
					t.Fatal(err)
				}
				descriptor, err := localruntime.NewDescriptor(root, resolved.paths.ProjectID, resolved.paths.SocketPath, localruntime.StateReady)
				if err != nil {
					t.Fatal(err)
				}
				if foreign {
					descriptor.ProjectRoot = t.TempDir()
					descriptor.ProjectRootDevice, descriptor.ProjectRootInode, err = localruntime.RootFileIdentity(descriptor.ProjectRoot)
					if err != nil {
						t.Fatal(err)
					}
				}
				descriptor.ProcessStartTicks++
				var raw []byte
				if stale {
					raw, err = json.Marshal(descriptor)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(resolved.paths.DescriptorPath, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
				listener, err := net.Listen("unix", descriptor.SocketPath)
				if err != nil {
					t.Fatal(err)
				}
				var effects atomic.Int32
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/health" {
						effects.Add(1)
						w.WriteHeader(500)
						return
					}
					_ = json.NewEncoder(w).Encode(healthDocument{ProtocolVersion: descriptor.ProtocolVersion, ProjectID: descriptor.ProjectID, InstanceNonce: descriptor.InstanceNonce, ProjectRoot: descriptor.ProjectRoot, ProjectRootDevice: descriptor.ProjectRootDevice, ProjectRootInode: descriptor.ProjectRootInode, State: "ready"})
				})}
				done := make(chan struct{})
				go func() { defer close(done); _ = server.Serve(listener) }()
				t.Cleanup(func() { _ = server.Close(); <-done })
				_, err = Ensure(ctx, root)
				want := "live server endpoint exists without a published descriptor"
				if stale {
					want = "stale descriptor points at a responding socket; refusing cleanup"
				}
				if foreign {
					want = "Another copy of this room is running from " + descriptor.ProjectRoot + ". Stop it there with teamup server down before using this copy."
				}
				if err == nil || err.Error() != want {
					t.Fatalf("Ensure = %v, want %s", err, want)
				}
				if effects.Load() != 0 {
					t.Fatal("endpoint received control")
				}
				if stale {
					got, err := os.ReadFile(resolved.paths.DescriptorPath)
					if err != nil || !bytes.Equal(raw, got) {
						t.Fatal("descriptor changed")
					}
				}
			})
		}
	}
}

func TestCopyguardHungForeignDescriptorForce(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := Init(ctx, root); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveLifecycle(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(t.TempDir(), resolved.paths.ProjectID, resolved.paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolved.paths.DescriptorPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = Down(ctx, root, true)
	want := "Another copy of this room is running from " + descriptor.ProjectRoot + ". Stop it there with teamup server down before using this copy."
	if err == nil || err.Error() != want {
		t.Fatalf("force = %v, want %s", err, want)
	}
	got, err := os.ReadFile(resolved.paths.DescriptorPath)
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatal("descriptor changed")
	}
}

func TestCopyguardServerHealthRootSnapshot(t *testing.T) {
	root := t.TempDir()
	device, inode, err := localruntime.RootFileIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	server := &childServer{projectRoot: root, projectRootDevice: device, projectRootInode: inode, state: "ready"}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	writer := httptest.NewRecorder()
	server.health(writer, httptest.NewRequest("GET", "/health", nil))
	var health healthDocument
	if err := json.Unmarshal(writer.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.ProtocolVersion != 2 || health.ProjectRoot != root || health.ProjectRootDevice != device || health.ProjectRootInode != inode {
		t.Fatalf("health did not preserve startup identity: %+v", health)
	}
}

func TestCopyguardGoneForeignDescriptorReconciles(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if _, err := Init(ctx, root); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveLifecycle(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(t.TempDir(), resolved.paths.ProjectID, resolved.paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	descriptor.ProcessStartTicks++ // confirmed replaced process, even though the PID is live
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolved.paths.DescriptorPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	// Ensure must pass stale reconciliation and reach executable selection. This
	// unit fixture deliberately has no installed core; the real start is I-1.
	_, err = Ensure(ctx, root)
	if err == nil || localruntime.IsRootRefusal(err) {
		t.Fatalf("stale copy blocked startup: %v", err)
	}
	if _, err := os.Stat(resolved.paths.DescriptorPath); !os.IsNotExist(err) {
		t.Fatalf("stale descriptor retained: %v", err)
	}
}
