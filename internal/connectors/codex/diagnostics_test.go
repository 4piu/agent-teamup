package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func TestInspectBootstrapClassifiesCodexOwnership(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		if state := InspectBootstrap(t.TempDir()); state != InstallNotInstalled {
			t.Fatalf("state = %q", state)
		}
	})

	t.Run("valid unrelated files remain absent", func(t *testing.T) {
		root := t.TempDir()
		writeCodexDiagnosticFile(t, root, "config.toml", []byte("model = \"keep\"\n"))
		writeCodexDiagnosticFile(t, root, "hooks.json", []byte("{\"description\":\"keep\"}\n"))
		if state := InspectBootstrap(root); state != InstallNotInstalled {
			t.Fatalf("state = %q", state)
		}
	})

	t.Run("installed", func(t *testing.T) {
		root := installCodexDiagnosticBootstrap(t)
		if state := InspectBootstrap(root); state != InstallInstalled {
			t.Fatalf("state = %q", state)
		}
	})

	t.Run("partial", func(t *testing.T) {
		root := installCodexDiagnosticBootstrap(t)
		if err := os.Remove(filepath.Join(root, ".codex", "hooks.json")); err != nil {
			t.Fatal(err)
		}
		if state := InspectBootstrap(root); state != InstallInvalid {
			t.Fatalf("state = %q", state)
		}
	})

	t.Run("modified managed block", func(t *testing.T) {
		root := installCodexDiagnosticBootstrap(t)
		path := filepath.Join(root, ".codex", "config.toml")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = []byte(strings.Replace(string(data), "cwd = "+quotedBootstrapPath(t, root), `cwd = "elsewhere"`, 1))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if state := InspectBootstrap(root); state != InstallInvalid {
			t.Fatalf("state = %q", state)
		}
	})

	for name, setup := range map[string]func(*testing.T, string){
		"foreign": func(t *testing.T, root string) {
			writeCodexDiagnosticFile(t, root, "config.toml", []byte("[mcp_servers.teamup]\ncommand = \"foreign\"\n"))
		},
		"malformed": func(t *testing.T, root string) {
			writeCodexDiagnosticFile(t, root, "hooks.json", []byte("{not-json"))
		},
		"oversized": func(t *testing.T, root string) {
			writeCodexDiagnosticFile(t, root, "config.toml", make([]byte, (1<<20)+1))
		},
		"symlinked target": func(t *testing.T, root string) {
			directory := filepath.Join(root, ".codex")
			if err := os.MkdirAll(directory, 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "outside")
			if err := os.WriteFile(target, []byte("model = \"foreign\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(directory, "config.toml")); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked directory": func(t *testing.T, root string) {
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(root, ".codex")); err != nil {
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

func installCodexDiagnosticBootstrap(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/opt/teamup/bin/teamup"), codexFixtureProgram("/opt/codex/bin/codex"), "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeCodexDiagnosticFile(t *testing.T, root, name string, data []byte) {
	t.Helper()
	directory := filepath.Join(root, ".codex")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEvidenceRecordsLandingProfile(t *testing.T) {
	evidence := Evidence()
	if evidence.Surface != "root conversations; the Teamup connector lands mail (own sessions through the native queue; managed sessions return in P6-2a)" || evidence.EvidenceStatus != "own-session landing verified (P4b-own); managed route staged to P6-2a" || evidence.EvidenceDate != "2026-10-30" || len(evidence.NativeRoutes) != 0 {
		t.Fatalf("evidence=%+v", evidence)
	}
}
