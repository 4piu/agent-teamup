package copilot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEvidenceReturnsExactIndependentProfile(t *testing.T) {
	got := Evidence()
	if got.AdapterID != AdapterID || got.AdapterVersion != AdapterVersion || got.SubjectNamespace != SubjectNamespace ||
		got.Harness != "GitHub Copilot CLI" || got.HarnessVersion != "1.0.86" || got.Platform != "linux/amd64" ||
		got.Surface != "foreground root sessions" || got.EvidenceStatus != "passing" || got.EvidenceDate != "2026-09-21" {
		t.Fatalf("unexpected evidence: %#v", got)
	}
	if len(got.Methods) != 1 || got.Methods[0].MethodID != EnqueueMethodID || got.Methods[0].ContractVersion != 1 ||
		got.Methods[0].SuccessBoundary != "Copilot accepted one queued user message for this exact session and returned its native message ID; model execution is not implied." {
		t.Fatalf("unexpected methods: %#v", got.Methods)
	}
	got.Methods[0].MethodID = "changed"
	if fresh := Evidence(); fresh.Methods[0].MethodID != EnqueueMethodID {
		t.Fatalf("Evidence returned shared method storage: %#v", fresh.Methods)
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
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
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
