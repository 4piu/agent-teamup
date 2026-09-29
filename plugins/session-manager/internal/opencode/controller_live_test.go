package opencode

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Run explicitly with TEAMUP_OPENCODE_LIVE=1. This gate uses isolated
// OpenCode data/config/cache roots and never invokes a model.
func TestLiveOwnedServiceLifecycleAndExactSession(t *testing.T) {
	if os.Getenv("TEAMUP_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_OPENCODE_LIVE=1 to run the model-free real-harness gate")
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is unavailable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	workspace := filepath.Join(root, "work")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: executable, Directory: workspace, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		if err := controller.Close(closeCtx); err != nil {
			t.Errorf("close owned service: %v", err)
		}
	}()
	session, err := controller.CreateSession(ctx, CreateOptions{
		Title: "Teamup live lifecycle gate",
		Model: &ModelRef{ProviderID: "opencode", ID: "ling-3.0-flash-fin-free", Variant: "low"},
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := controller.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != session.ID || loaded.Location.Directory != workspace {
		t.Fatalf("loaded session = %#v", loaded)
	}
	if _, err := controller.ListModels(ctx); err != nil {
		t.Fatalf("list models: %v", err)
	}
	active, err := controller.SessionActive(ctx, session.ID)
	if err != nil || active {
		t.Fatalf("session active=%v err=%v", active, err)
	}
	target := ModelRef{ProviderID: "teamup-fixture", ID: "nested/model", Variant: "deep"}
	switched, err := controller.SwitchModel(ctx, session.ID, target)
	if err != nil || switched.ID != session.ID || switched.Model == nil || *switched.Model != target {
		t.Fatalf("switched session=%#v err=%v", switched, err)
	}
	resolved, err := controller.GetSession(ctx, session.ID)
	if err != nil || resolved.ID != session.ID {
		t.Fatalf("exact read=%#v err=%v", resolved, err)
	}
	if err := controller.WaitIdle(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if err := controller.DeleteSession(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
}

// This probe is model-free: it checks whether OpenCode's exact-ID lookup can
// recover a session after the room is moved and the owned service restarts.
func TestLiveExactSessionAfterWorkspaceMove(t *testing.T) {
	if os.Getenv("TEAMUP_OPENCODE_LIVE") != "1" {
		t.Skip("set TEAMUP_OPENCODE_LIVE=1 to run the model-free real-harness gate")
	}
	executable, err := exec.LookPath("opencode")
	if err != nil {
		t.Skip("opencode is unavailable")
	}
	for _, move := range []string{"whole-project", "teamup-only"} {
		t.Run(move, func(t *testing.T) {
			root := t.TempDir()
			before, after := filepath.Join(root, "before"), filepath.Join(root, "after")
			if err := os.Mkdir(before, 0o700); err != nil {
				t.Fatal(err)
			}
			environment := append(os.Environ(),
				"XDG_DATA_HOME="+filepath.Join(root, "data"),
				"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
				"XDG_CACHE_HOME="+filepath.Join(root, "cache"),
			)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			first, err := Launch(ctx, LaunchOptions{Executable: executable, Directory: before, Environment: environment})
			if err != nil {
				t.Fatal(err)
			}
			session, err := first.CreateSession(ctx, CreateOptions{Title: "Teamup disposable relocation probe"})
			if err != nil {
				_ = first.Close(context.Background())
				t.Fatal(err)
			}
			if err := first.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if move == "whole-project" {
				if err := os.Rename(before, after); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(after, 0o700); err != nil {
				t.Fatal(err)
			}
			second, err := Launch(ctx, LaunchOptions{Executable: executable, Directory: after, Environment: environment})
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close(context.Background())
			loaded, err := second.GetSession(ctx, session.ID)
			if err != nil {
				t.Fatalf("exact session %q after move: %v", session.ID, err)
			}
			if loaded.ID != session.ID {
				t.Fatalf("exact lookup changed session: created=%q loaded=%q", session.ID, loaded.ID)
			}
			t.Logf("created session=%q location=%q; moved lookup location=%q", session.ID, session.Location.Directory, loaded.Location.Directory)
		if err := second.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(session.ID)+"/move", nil, map[string]string{"directory": after}, nil); err != nil {
			t.Fatalf("native session move: %v", err)
		}
		if err := second.WaitIdle(ctx, session.ID); err != nil {
			t.Fatalf("wait for native move: %v", err)
		}
		loaded, err = second.GetSession(ctx, session.ID)
			if err != nil {
				t.Fatalf("exact session %q after native move: %v", session.ID, err)
			}
			if loaded.Location.Directory != after {
				t.Fatalf("native session still points at old workspace %q, want %q", loaded.Location.Directory, after)
			}
			if err := second.DeleteSession(ctx, session.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}
