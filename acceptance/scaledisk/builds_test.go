//go:build acceptance

package scaledisk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// cloneSource makes a clean git checkout of the repository under test where
// plugin sources can be changed and committed.
func (f *fixture) cloneSource() string {
	f.t.Helper()
	dir := filepath.Join(f.root, "source")
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=sd", "GIT_AUTHOR_EMAIL=sd@example.invalid", "GIT_COMMITTER_NAME=sd", "GIT_COMMITTER_EMAIL=sd@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			f.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("clone", "--quiet", "--local", f.repoRoot(), dir)
	return dir
}

// changePlugins edits the bundled notices of both plugins and commits, so
// every install --from yields a new build of each.
func (f *fixture) changePlugins(src, tag string) {
	f.t.Helper()
	for _, p := range a19Plugins() {
		path := filepath.Join(src, "plugins", p, "THIRD_PARTY_NOTICES.txt")
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			f.t.Fatalf("fixture precondition: %v", err)
		}
		_, _ = file.WriteString("\nscaledisk change " + tag + "\n")
		file.Close()
	}
	for _, args := range [][]string{{"add", "-A", "plugins"}, {"commit", "--quiet", "-m", "scaledisk " + tag}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=sd", "GIT_AUTHOR_EMAIL=sd@example.invalid", "GIT_COMMITTER_NAME=sd", "GIT_COMMITTER_EMAIL=sd@example.invalid")
		if out, err := cmd.CombinedOutput(); err != nil {
			f.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func (f *fixture) installPlugins(src string) {
	f.t.Helper()
	cmd := exec.Command(f.entry(), append([]string{"install", "--from", src}, pluginFlags()...)...)
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0",
		"GOMODCACHE="+goEnvValue("GOMODCACHE"), "GOCACHE="+goEnvValue("GOCACHE"), "GOROOT="+goEnvValue("GOROOT"))
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("fixture precondition: install --from: %v\n%s", err, out)
	}
}

// a19Plugins is the plugin set the install cases change: session-manager by
// default; SD_A19_PLUGINS="session-manager,webui" adds the Web UI plugin, whose
// install runs npm ci and npm run build.
func a19Plugins() []string {
	if v := os.Getenv("SD_A19_PLUGINS"); v != "" {
		return strings.Split(v, ",")
	}
	return []string{"session-manager"}
}

func pluginFlags() []string {
	var out []string
	for _, p := range a19Plugins() {
		out = append(out, "--plugin", p)
	}
	return out
}

func goEnvValue(name string) string {
	out, _ := exec.Command("go", "env", name).Output()
	return strings.TrimSpace(string(out))
}

// builds returns the build folders present under programs/plugins per plugin.
func (f *fixture) builds() map[string][]string {
	out := map[string][]string{}
	root := filepath.Join(f.teamup(), "programs", "plugins")
	plugins, _ := os.ReadDir(root)
	for _, p := range plugins {
		versions, _ := os.ReadDir(filepath.Join(root, p.Name()))
		for _, v := range versions {
			bundles, _ := os.ReadDir(filepath.Join(root, p.Name(), v.Name()))
			for _, b := range bundles {
				out[p.Name()] = append(out[p.Name()], filepath.ToSlash(filepath.Join("programs", "plugins", p.Name(), v.Name(), b.Name())))
			}
		}
	}
	return out
}

// selected maps each plugin to the bundle folder toolchain.json selects.
func (f *fixture) selected() map[string]string {
	data, err := os.ReadFile(filepath.Join(f.teamup(), "toolchain.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var doc struct {
		Plugins map[string]struct {
			Manifest string `json:"manifest"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for id, p := range doc.Plugins {
		out[id] = strings.TrimPrefix(filepath.ToSlash(filepath.Dir(p.Manifest)), ".teamup/")
	}
	return out
}

func (f *fixture) checkOneBuildEach(label string) {
	f.t.Helper()
	sel, have := f.selected(), f.builds()
	for id, want := range sel {
		if got := have[id]; len(got) != 1 || got[0] != want {
			f.t.Errorf("%s: %s has builds %v, want only the selected %s", label, id, got, want)
		}
	}
	for id := range have {
		if _, ok := sel[id]; !ok {
			f.t.Errorf("%s: programs/plugins/%s is not an installed plugin", label, id)
		}
	}
	data, err := os.ReadFile(filepath.Join(f.teamup(), "plugin-bundles.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var bundles struct {
		Bundles map[string]json.RawMessage `json:"bundles"`
	}
	_ = json.Unmarshal(data, &bundles)
	var listed, want []string
	for k := range bundles.Bundles {
		listed = append(listed, k)
	}
	for _, v := range sel {
		want = append(want, v)
	}
	sort.Strings(listed)
	sort.Strings(want)
	if strings.Join(listed, ",") != strings.Join(want, ",") {
		f.t.Errorf("%s: plugin-bundles.json lists %v, want %v", label, listed, want)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.teamup(), "programs", "core")); len(entries) != 1 || entries[0].Name() != "teamup-core" {
		f.t.Errorf("%s: programs/core holds %v, want only teamup-core", label, entries)
	}
}

// A-19: superseded builds are gone after a start and after a stopped install (R-24, R-25).
func TestA19SupersededBuildsRemoved(t *testing.T) {
	f := newFixture(t)
	src := f.cloneSource()
	f.installPlugins(src) // the first selected build, room stopped
	f.up()
	for _, tag := range []string{"one", "two", "three"} {
		f.changePlugins(src, tag)
		f.installPlugins(src)
	}
	f.restart()
	f.checkOneBuildEach("after three installs while running and a restart")
	f.down()
	f.changePlugins(src, "four")
	f.installPlugins(src)
	f.checkOneBuildEach("after an install with the room stopped")
}
