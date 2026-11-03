package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/opencodebootstrap"
)

// fixtureRepo makes a git checkout with a cmd/teamup folder, the given main
// program for it and `extra` tracked files.
func fixtureRepo(t *testing.T, program string, extra int) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, text string) {
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module fixture\n\ngo 1.21\n")
	write("cmd/teamup/main.go", program)
	for i := 0; i < extra; i++ {
		write(fmt.Sprintf("data/d%03d/f%05d.txt", i%100, i), strings.Repeat("x", 512))
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "fixture"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func useGoCaches(t *testing.T) {
	t.Helper()
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		out, err := exec.Command("go", "env", key).Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, strings.TrimSpace(string(out)))
	}
}

func buildRuns(t *testing.T, home string) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(home, ".cache", "teamup", "build"))
	var runs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "run-") {
			runs = append(runs, filepath.Join(home, ".cache", "teamup", "build", entry.Name()))
		}
	}
	return runs
}

// A-1 (install.md §4 rule 3): a build that doesn't run as the launcher never
// replaces the working one.
func TestSelfUpdateKeepsTheLauncherWhenTheBuildDoesNotRun(t *testing.T) {
	useGoCaches(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	source := fixtureRepo(t, "package main\n\nimport \"os\"\n\nfunc main() { os.Exit(1) }\n", 0)
	target := filepath.Join(home, ".local", "bin", "teamup")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("old launcher"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := runSelfUpdate([]string{"--from", source})
	if err == nil || err.Error() != "self-update: the built launcher doesn't run." {
		t.Fatalf("error = %v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "old launcher" {
		t.Fatalf("launcher replaced: %q", data)
	}
	if entries, _ := os.ReadDir(filepath.Dir(target)); len(entries) != 1 {
		t.Fatalf("temporary build left behind: %v", entries)
	}
}

// A-2 (install.md §5.3): a run holds its lock from the moment its folder
// exists, so a second run started while the first is still copying never
// sweeps the first run's folder away.
func TestSecondRunDoesNotSweepAFolderThatIsStillBeingFilled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const files = 20000
	source := fixtureRepo(t, "package main\n\nfunc main() {}\n", files)
	type staged struct {
		dir     string
		cleanup func()
		err     error
	}
	first := make(chan staged, 1)
	go func() {
		dir, cleanup, err := stageSource(context.Background(), source)
		first <- staged{dir, cleanup, err}
	}()
	deadline := time.Now().Add(10 * time.Second)
	// Start the second run once the first has copied part of the source.
	for {
		runs := buildRuns(t, home)
		if len(runs) == 1 {
			if _, err := os.Stat(filepath.Join(runs[0], "data", "d010")); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the first run never got going")
		}
		time.Sleep(time.Millisecond)
	}
	_, cleanupSecond, err := stageSource(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	result := <-first
	if result.err != nil {
		t.Fatal(result.err)
	}
	defer result.cleanup()
	for i := 0; i < files; i++ {
		path := filepath.Join(result.dir, "data", fmt.Sprintf("d%03d", i%100), fmt.Sprintf("f%05d.txt", i))
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the first run's folder was swept while it was being filled: %v", err)
		}
	}
}

// A-3 (install.md §5.3 rule 5): SIGTERM during the source copy ends the run
// and removes its folder. The handler must already be installed then; without
// it the signal would kill the process and leave the folder behind.
func TestSigtermDuringTheSourceCopyRemovesTheRunFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	source := fixtureRepo(t, "package main\n\nfunc main() {}\n", 20000)
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for len(buildRuns(t, home)) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}()
	if err := installFrom(selected, fromOptions{source: source}); err == nil {
		t.Fatal("an interrupted install succeeded")
	}
	if runs := buildRuns(t, home); len(runs) != 0 {
		t.Fatalf("run folder left behind: %v", runs)
	}
}

// A-4 (install.md §9 rule 5): install --from with the core refreshes an
// existing Teamup-owned OpenCode plugin from the new core, as the prebuilt
// path does.
func TestInstallFromRefreshesAStaleOwnedOpenCodePlugin(t *testing.T) {
	repository, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "checkout")
	if out, err := exec.Command("git", "clone", "--quiet", "--no-hardlinks", repository, source).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	useGoCaches(t)
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := opencodebootstrap.PlanBootstrap(root, "/opt/teamup/bin/teamup", selected.Binding.ProjectID)
	if err != nil || opencodebootstrap.ApplyBootstrap(root, plan) != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	plugin := filepath.Join(root, ".opencode", "plugins", "teamup.js")
	current, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "// Code generated by Teamup. DO NOT EDIT.\n// teamup-opencode-plugin:v1 sha256:"
	older := append(append([]byte(nil), current[len(prefix)+64+2:]...), []byte("\n// an older bundle\n")...)
	stale := append([]byte(prefix+fmt.Sprintf("%x", sha256.Sum256(older))+"\n\n"), older...)
	if err := os.WriteFile(plugin, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installFrom(selected, fromOptions{source: source, core: true}); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(plugin)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(after, stale) {
		t.Fatal("install --from left the stale owned plugin as it was")
	}
	if !bytes.Equal(after, current) {
		t.Fatal("the refreshed plugin is not the new core's rendering")
	}
}

// A-5 (install.md §8 rule 2): plugin lines are sorted by plugin ID and each
// has the stated form for its kind, with the path never empty.
func TestVersionOriginLinesAreSortedAndInTheStatedForm(t *testing.T) {
	commit := "0123456789abcdef0123456789abcdef01234567"
	clean, dirty := false, true
	doc := toolchain.Document{
		Core: toolchain.Core{Origin: toolchain.Origin{Kind: "dir", Path: "/src/teamup", Commit: &commit, Dirty: &clean}},
		Plugins: map[string]toolchain.Plugin{
			"teamup.webui":           {Origin: toolchain.Origin{Kind: "release", Path: "webui@1.2.3"}},
			"teamup.session-manager": {Origin: toolchain.Origin{Kind: "dir", Path: "/src/teamup", Commit: &commit, Dirty: &dirty}},
			"teamup.discord-bridge":  {Origin: toolchain.Origin{Kind: "local", Path: "/opt/bundles/discord"}},
		},
	}
	var out bytes.Buffer
	writeOrigins(&out, doc)
	want := strings.Join([]string{
		"core from /src/teamup at 0123456789ab",
		"teamup.discord-bridge from /opt/bundles/discord (local, origin unknown)",
		"teamup.session-manager from /src/teamup at 0123456789ab (uncommitted changes)",
		"teamup.webui from webui@1.2.3 (release, origin unknown)",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("got:\n%swant:\n%s", out.String(), want)
	}
}
