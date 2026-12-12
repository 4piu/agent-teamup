package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/testenv"
)

// stoppedProject makes a project with no running room and runs commands in it.
func stoppedProject(t *testing.T) (settingsFile string, run func(args ...string) (int, string, string)) {
	t.Helper()
	root := t.TempDir()
	if _, err := runtimecore.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	folder, err := runtimecore.ConfigPath(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsFile = filepath.Join(folder, "settings.json")
	if err := os.WriteFile(settingsFile, []byte(`{"format_version":2,"excerpt_bytes":300}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return settingsFile, func(args ...string) (int, string, string) {
		var out, diagnostic bytes.Buffer
		code := RunWithIO(append([]string{"config"}, args...), os.Getenv, strings.NewReader(""), &out, &diagnostic)
		return code, out.String(), diagnostic.String()
	}
}

// With the room stopped, show exits 0, says so first, and gives the saved
// and default values with the running value as a dash. It is never empty.
func TestConfigShowWithTheRoomStoppedShowsSavedValues(t *testing.T) {
	settingsFile, run := stoppedProject(t)
	code, out, diagnostic := run("show")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if code != ExitOK || diagnostic != "" || lines[0] != "The room isn't running. Showing saved values." {
		t.Fatalf("exit %d, first line %q, diagnostic %q", code, lines[0], diagnostic)
	}
	var excerpt string
	for _, line := range lines {
		if strings.HasPrefix(line, "excerpt_bytes:") {
			excerpt = line
		}
	}
	if !strings.Contains(excerpt, "saved 300") || !strings.Contains(excerpt, "running —") || !strings.Contains(excerpt, "Default 2048") {
		t.Fatalf("excerpt_bytes line = %q", excerpt)
	}
	if !strings.Contains(out, "Configuration ") {
		t.Fatalf("no revision line: %s", out)
	}
	if !strings.Contains(out, "templates.json: none (built-in choices only)\n") {
		t.Fatalf("missing note about absent folder templates: %s", out)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(settingsFile), "templates.json"), []byte("{  }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, diagnostic := run("show"); code != ExitOK || !strings.Contains(out, "templates.json: 5 bytes\n") {
		t.Fatalf("folder templates size: exit %d, output %q, diagnostic %q", code, out, diagnostic)
	}

	code, out, _ = run("show", "--json")
	var parsed struct {
		Running       bool                   `json:"running"`
		Configuration httpapi.ConfigDocument `json:"configuration"`
	}
	if code != ExitOK || json.Unmarshal([]byte(out), &parsed) != nil || parsed.Running || len(parsed.Configuration.Revision) != 12 || len(parsed.Configuration.Entries) == 0 {
		t.Fatalf("show --json: exit %d, %s", code, out)
	}
}

func TestConfigShowDisplaysWarningClassProblemsAndValidDefaults(t *testing.T) {
	file, run := stoppedProject(t)
	if err := os.WriteFile(file, []byte(`{"format_version":2,"excerpt_bytes":1,"nope":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := run("show")
	if code != ExitOK || diagnostic != "" || !strings.Contains(out, "settings.json: excerpt_bytes:") || !strings.Contains(out, "settings.json: nope: unknown key") {
		t.Fatalf("exit %d, out %q, diagnostic %q", code, out, diagnostic)
	}
}

// With the room stopped, set validates and writes the file privately; a
// refused value changes nothing.
func TestConfigSetWithTheRoomStopped(t *testing.T) {
	file, run := stoppedProject(t)
	code, out, diagnostic := run("set", "excerpt_bytes", "400")
	if code != ExitOK || diagnostic != "" || !strings.HasPrefix(out, "Saved configuration ") {
		t.Fatalf("exit %d, out %q, diagnostic %q", code, out, diagnostic)
	}
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), `"excerpt_bytes": 400`) && !strings.Contains(string(data), `"excerpt_bytes":400`) {
		t.Fatalf("file = %s, %v", data, err)
	}
	testenv.AssertPrivateFixture(t, file, 0o600)
	before := string(data)
	for _, args := range [][]string{{"set", "excerpt_bytes", "1"}, {"set", "nope", "1"}, {"set", "excerpt_bytes", `"text"`}} {
		code, _, diagnostic := run(args...)
		if code != ExitFailure || !strings.Contains(diagnostic, "settings.json: "+args[1]+":") {
			t.Fatalf("%v: exit %d, diagnostic %q", args, code, diagnostic)
		}
	}
	if after, _ := os.ReadFile(file); string(after) != before {
		t.Fatalf("a refused write changed the file:\n%s\n%s", before, after)
	}
}

func TestConfigReloadWithTheRoomStopped(t *testing.T) {
	_, run := stoppedProject(t)
	code, out, _ := run("reload")
	if code != ExitOK || out != "The room isn't running. Changes apply when it starts.\n" {
		t.Fatalf("exit %d, out %q", code, out)
	}
}

func TestConfigPathAndUsage(t *testing.T) {
	file, run := stoppedProject(t)
	if code, out, _ := run("path"); code != ExitOK || strings.TrimSpace(out) != filepath.Dir(file) {
		t.Fatalf("path: exit %d, %q", code, out)
	}
	for _, args := range [][]string{{}, {"bogus"}, {"set", "only-a-key"}, {"show", "--bogus"}, {"reload", "extra"}, {"path", "extra"}} {
		if code, _, diagnostic := run(args...); code != ExitUsage || diagnostic == "" {
			t.Errorf("%v: exit %d, diagnostic %q", args, code, diagnostic)
		}
	}
}

// The running room's answers are rendered exactly as the contract words them.
func TestConfigRunningOutputWording(t *testing.T) {
	entry := httpapi.ConfigEntry{Key: "idle_timeout_ms", Saved: int64(1200000), Running: int64(600000), Default: int64(600000), StartOnly: true, Pending: true, Meaning: "Idle time before the room stops."}
	want := "idle_timeout_ms: saved 1200000, running 600000 (applies at next start). Default 600000. Start-only. Idle time before the room stops."
	if got := formatConfigEntry(entry, true); got != want {
		t.Fatalf("pending line:\n%s\nwant\n%s", got, want)
	}
	live := httpapi.ConfigEntry{Key: "excerpt_bytes", Saved: int64(300), Running: int64(300), Default: int64(2048), Meaning: "Characters kept in an excerpt."}
	if got := formatConfigEntry(live, true); strings.Contains(got, "applies at next start") || !strings.HasPrefix(got, "excerpt_bytes: 300.") {
		t.Fatalf("live line = %q", got)
	}
	var out, diagnostic bytes.Buffer
	for _, test := range []struct {
		result httpapi.ConfigReloadResult
		want   string
		code   int
	}{
		{httpapi.ConfigReloadResult{Outcome: "applied", Revision: "0123456789ab", Lines: []string{"excerpt_bytes: 2048 → 300"}}, "Applied configuration 0123456789ab.\nexcerpt_bytes: 2048 → 300\n", ExitOK},
		{httpapi.ConfigReloadResult{Outcome: "unchanged", Revision: "0123456789ab"}, "No changes. Configuration 0123456789ab.\n", ExitOK},
		{httpapi.ConfigReloadResult{Outcome: "refused", Problems: []string{"settings.json: excerpt_bytes: must be at least 512"}}, "Nothing applied.\nsettings.json: excerpt_bytes: must be at least 512\n", ExitFailure},
	} {
		out.Reset()
		diagnostic.Reset()
		if code := writeReloadResult(&out, test.result); code != test.code || out.String() != test.want {
			t.Errorf("%s: exit %d, out %q", test.result.Outcome, code, out.String())
		}
	}
}

func TestConfigSetRefusesDisplayedRevisionAfterExternalWrite(t *testing.T) {
	file, run := stoppedProject(t)
	revision := func() string {
		t.Helper()
		code, out, diagnostic := run("show", "--json")
		var result struct{ Configuration httpapi.ConfigDocument }
		if code != ExitOK || json.Unmarshal([]byte(out), &result) != nil || result.Configuration.Revision == "" {
			t.Fatalf("show: exit %d, stdout %q, stderr %q", code, out, diagnostic)
		}
		return result.Configuration.Revision
	}
	shown := revision()
	edited := []byte(`{"format_version":2,"excerpt_bytes":520}`)
	if err := os.WriteFile(file, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ConfigMenuRevision, shown)
	if code, _, diagnostic := run("set", "excerpt_bytes", "640"); code != ExitFailure ||
		strings.TrimSpace(diagnostic) != configprovider.ErrStale.Error() {
		t.Fatalf("stale set: exit %d, stderr %q", code, diagnostic)
	}
	if contents, err := os.ReadFile(file); err != nil || !bytes.Equal(contents, edited) {
		t.Fatalf("external edit changed: %s, %v", contents, err)
	}
	t.Setenv(ConfigMenuRevision, revision())
	if code, out, diagnostic := run("set", "excerpt_bytes", "640"); code != ExitOK || !strings.HasPrefix(out, "Saved configuration ") || diagnostic != "" {
		t.Fatalf("refreshed set: exit %d, stdout %q, stderr %q", code, out, diagnostic)
	}
}
