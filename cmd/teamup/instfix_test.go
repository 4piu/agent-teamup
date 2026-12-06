package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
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

func buildRuns(t *testing.T) []string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cache, "teamup", "build")
	entries, _ := os.ReadDir(root)
	var runs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "run-") {
			runs = append(runs, filepath.Join(root, entry.Name()))
		}
	}
	return runs
}

func setInstallFixtureHome(t *testing.T, home string) string {
	t.Helper()
	localAppData := filepath.Join(home, "LocalAppData")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	return localAppData
}

func installedLauncherFixturePath(home, localAppData string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(localAppData, "Programs", "Teamup", "bin", "teamup.exe")
	}
	return filepath.Join(home, ".local", "bin", "teamup")
}

// A-1 (install.md §4 rule 3): a build that doesn't run as the launcher never
// replaces the working one.
func TestSelfUpdateKeepsTheLauncherWhenTheBuildDoesNotRun(t *testing.T) {
	useGoCaches(t)
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	source := fixtureRepo(t, "package main\n\nimport \"os\"\n\nfunc main() { os.Exit(1) }\n", 0)
	target := installedLauncherFixturePath(home, localAppData)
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
	setInstallFixtureHome(t, home)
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
		runs := buildRuns(t)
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
			"teamup.example-bridge":  {Origin: toolchain.Origin{Kind: "local", Path: "/opt/bundles/example"}},
		},
	}
	var out bytes.Buffer
	writeOrigins(&out, doc)
	want := strings.Join([]string{
		"core from /src/teamup at 0123456789ab",
		"teamup.example-bridge from /opt/bundles/example (local, origin unknown)",
		"teamup.session-manager from /src/teamup at 0123456789ab (uncommitted changes)",
		"teamup.webui from webui@1.2.3 (release, origin unknown)",
	}, "\n") + "\n"
	if out.String() != want {
		t.Fatalf("got:\n%swant:\n%s", out.String(), want)
	}
}
