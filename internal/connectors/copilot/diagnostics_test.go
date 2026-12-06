package copilot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func TestEvidenceReturnsExactIndependentProfile(t *testing.T) {
	got := Evidence()
	if got.AdapterID != AdapterID || got.AdapterVersion != AdapterVersion || got.SubjectNamespace != SubjectNamespace ||
		got.Harness != "GitHub Copilot CLI" || got.HarnessVersion != "1.0.86" || got.Platform != "linux/amd64" ||
		got.Surface != "foreground root sessions; mail is queued with session.send" || got.EvidenceStatus != "enqueue receipt verified on Copilot 1.0.105 (probes C and E)" || got.EvidenceDate != "2026-09-21" {
		t.Fatalf("unexpected evidence: %#v", got)
	}
	if len(got.NativeRoutes) != 1 || got.NativeRoutes[0].Route != "copilot/enqueue" ||
		got.NativeRoutes[0].SuccessBoundary != "Mail is queued in Copilot with session.send; the extension reports when Copilot takes it." {
		t.Fatalf("unexpected native routes: %#v", got.NativeRoutes)
	}
	got.NativeRoutes[0].Route = "changed"
	if fresh := Evidence(); fresh.NativeRoutes[0].Route != EnqueueRouteID {
		t.Fatalf("Evidence returned shared route storage: %#v", fresh.NativeRoutes)
	}
}

func TestInspectBootstrapClassifiesCopilotOwnership(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		if state := InspectBootstrap(t.TempDir()); state != InstallNotInstalled {
			t.Fatalf("state = %q", state)
		}
	})

	t.Run("installed", func(t *testing.T) {
		root := t.TempDir()
		installCopilotDiagnosticBootstrap(t, root)
		if state := InspectBootstrap(root); state != InstallInstalled {
			t.Fatalf("state = %q", state)
		}
	})

	for name, setup := range map[string]func(*testing.T, string){
		"foreign": func(t *testing.T, root string) {
			writeCopilotDiagnosticExtension(t, root, []byte("// foreign extension\n"))
		},
		"malformed envelope": func(t *testing.T, root string) {
			writeCopilotDiagnosticExtension(t, root, []byte(extensionEnvelopePrefix+"bad"))
		},
		"modified checksum": func(t *testing.T, root string) {
			installCopilotDiagnosticBootstrap(t, root)
			path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
			file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteString("// changed\n"); err != nil {
				file.Close()
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		},
		"oversized": func(t *testing.T, root string) {
			writeCopilotDiagnosticExtension(t, root, make([]byte, maxExtensionBytes+1))
		},
		"symlinked target": func(t *testing.T, root string) {
			path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "foreign.mjs")
			if err := os.WriteFile(target, []byte("foreign"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked parent": func(t *testing.T, root string) {
			if err := os.Symlink(t.TempDir(), filepath.Join(root, ".github")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			setup(t, root)
			if state := InspectBootstrap(root); state != InstallInvalid {
				t.Fatalf("state = %q", state)
			}
		})
	}

	t.Run("relative root", func(t *testing.T) {
		if state := InspectBootstrap("."); state != InstallInvalid {
			t.Fatalf("state = %q", state)
		}
	})
}

func installCopilotDiagnosticBootstrap(t *testing.T, root string) {
	t.Helper()
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
}

func writeCopilotDiagnosticExtension(t *testing.T, root string, data []byte) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(extensionRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
