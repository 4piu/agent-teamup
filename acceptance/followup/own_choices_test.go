//go:build acceptance

package followup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Things the person chose, in their own folders: a plugin folder they made, a
// core program they built, their own links, their own home. None of them is
// refused for its mode, owner, links or contents, and what must still be
// refused says so in plain words. No model is called.

func entryOut(f *fixture, entry string, args ...string) (string, error) {
	cmd := exec.Command(entry, args...)
	cmd.Dir, cmd.Env = f.project, f.env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func noOwnerWords(t *testing.T, what, text string) {
	t.Helper()
	for _, phrase := range []string{"unsafe", "group-writable", "world-writable", "writable by", "owned by", "differs from its digest", "link count"} {
		if strings.Contains(strings.ToLower(text), phrase) {
			t.Fatalf("%s says %q, which a person who chose that folder must not read:\n%s", what, phrase, text)
		}
	}
}

func hostListed(f *fixture, owner string) {
	f.t.Helper()
	f.waitFor(30*time.Second, func() bool {
		res := f.do(http.MethodGet, "/v1/hosts", owner, nil)
		var hosts struct {
			Hosts []struct {
				Report json.RawMessage `json:"report"`
			} `json:"hosts"`
		}
		return res.Status == http.StatusOK && json.Unmarshal(res.Body, &hosts) == nil && len(hosts.Hosts) == 1 && string(hosts.Hosts[0].Report) != "null"
	}, "the plugin's host listed with its capability report")
}

// A plugin folder from an ordinary place: 0775 folders, group-writable files,
// and a hard link between two members, installed and used.
func TestChosenPluginFolderInstalls(t *testing.T) {
	f := newFixture(t)
	bundle, entry := f.sessionManagerBundle()
	if err := filepath.WalkDir(bundle, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(path, 0o775)
		}
		if strings.HasSuffix(path, "teamup-session-manager") {
			return os.Chmod(path, 0o775) // the program stays runnable
		}
		return os.Chmod(path, 0o664)
	}); err != nil {
		t.Fatalf("fixture precondition: make the plugin folder group-writable: %v", err)
	}
	mustMode(t, bundle, 0o775)
	mustMode(t, filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), 0o664)
	notices := filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")
	linked := filepath.Join(bundle, "schemas", "linked-notices.txt")
	if err := os.MkdirAll(filepath.Dir(linked), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(notices, linked); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(notices)
	if err != nil || info.Sys().(*syscall.Stat_t).Nlink != 2 {
		t.Fatalf("fixture precondition: two members share one file: %v %+v", err, info)
	}
	out, err := entryOut(f, entry, "install", bundle)
	if err != nil {
		t.Fatalf("install of the plugin folder failed: %v\n%s", err, out)
	}
	noOwnerWords(t, "install", out)
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	hostListed(f, f.operator())
}

// A core program the person built, in a group-writable folder, with two names
// for one file, is installed and the room runs on it. (A root-owned or
// other-user file cannot be made without root here, so this arm is group-writable.)
func TestChosenCoreProgramInstalls(t *testing.T) {
	f := newFixture(t)
	_, entry := f.sessionManagerBundle()
	dir := filepath.Join(f.root, "my-core")
	if err := os.Mkdir(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "teamup-core")
	if err := os.WriteFile(program, data, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(program, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(program, filepath.Join(dir, "teamup-core-second-name")); err != nil {
		t.Fatal(err)
	}
	out, err := entryOut(f, entry, "install", program)
	if err != nil {
		t.Fatalf("install of the core program failed: %v\n%s", err, out)
	}
	noOwnerWords(t, "install", out)
	f.up()
	if out, errOut, code := f.run("check"); code != 0 {
		t.Fatalf("check on the installed core exited %d\n%s\n%s", code, out, errOut)
	}
}

// Installing the version that is already installed, over a bundle whose files
// were changed, puts the package's files back and succeeds.
func TestSameVersionReinstallRestoresFiles(t *testing.T) {
	f := newFixture(t)
	bundle, entry := f.sessionManagerBundle()
	if out, err := entryOut(f, entry, "install", bundle); err != nil {
		t.Fatalf("fixture precondition: first install: %v\n%s", err, out)
	}
	var installed string
	_ = filepath.WalkDir(filepath.Join(f.teamup(), "programs", "plugins"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "THIRD_PARTY_NOTICES.txt" {
			installed = path
		}
		return nil
	})
	if installed == "" {
		t.Fatal("fixture precondition: the installed plugin tree has no notices file")
	}
	want, err := os.ReadFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(installed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("edited by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := entryOut(f, entry, "install", bundle)
	if err != nil {
		t.Fatalf("reinstall over an edited bundle failed: %v\n%s", err, out)
	}
	noOwnerWords(t, "reinstall", out)
	got, err := os.ReadFile(installed)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the package's file was not restored: %v\n%q", err, got)
	}
}

// The person keeps their app config in their own dotfiles and links it into the
// project. Connecting updates the file through the link and leaves the link; a
// link to nothing is refused in plain words that name it.
func TestConnectorConfigThroughPersonsLink(t *testing.T) {
	f := newFixture(t)
	dotfiles := filepath.Join(f.root, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o700); err != nil {
		t.Fatal(err)
	}
	link := func(target, at string, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(target, at); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		app, at, target, content, expect string
	}{
		{"claude", filepath.Join(f.project, ".mcp.json"), filepath.Join(dotfiles, "claude-mcp.json"), "{}\n", "teamup"},
		{"codex", filepath.Join(f.project, ".codex", "config.toml"), filepath.Join(dotfiles, "codex-config.toml"), "# mine\n", "teamup"},
	}
	for _, c := range cases {
		link(c.target, c.at, c.content)
		out, errOut, code := f.run("connector", c.app, "install")
		if code != 0 {
			t.Fatalf("%s: connect through the person's link exited %d\n%s\n%s", c.app, code, out, errOut)
		}
		noOwnerWords(t, c.app+" connect", out+errOut)
		if info, err := os.Lstat(c.at); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: the person's link at %s was replaced: %v %v", c.app, c.at, info, err)
		}
		data, err := os.ReadFile(c.target)
		if err != nil || !strings.Contains(strings.ToLower(string(data)), c.expect) {
			t.Fatalf("%s: the linked file was not updated: %v\n%s", c.app, err, data)
		}
		// The same link, now pointing at nothing, is refused and named.
		if err := os.Remove(c.target); err != nil {
			t.Fatal(err)
		}
		out, errOut, code = f.run("connector", c.app, "install")
		if code == 0 {
			t.Fatalf("%s: a link to nothing was accepted\n%s\n%s", c.app, out, errOut)
		}
		if !strings.Contains(out+errOut, c.at) {
			t.Fatalf("%s: the refusal does not name %s:\n%s\n%s", c.app, c.at, out, errOut)
		}
		if info, err := os.Lstat(c.at); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s: the refused link at %s was replaced: %v %v", c.app, c.at, info, err)
		}
		if _, err := os.Lstat(c.target); err == nil {
			t.Fatalf("%s: the refused link's target %s was created", c.app, c.target)
		}
		noOwnerWords(t, c.app+" refusal", out+errOut)
		t.Logf("%s: dangling link refused: %s%s", c.app, out, errOut)
	}
}

// The folders above the project may be links (a linked home, a linked work
// folder); the room still starts, writes its log and passes check.
func TestLogWriterUnderLinkedHome(t *testing.T) {
	f := newFixture(t)
	real := filepath.Join(f.root, "home")
	linkedHome := filepath.Join(f.root, "home-link")
	if err := os.Symlink(real, linkedHome); err != nil {
		t.Fatal(err)
	}
	for i, entry := range f.env {
		if strings.HasPrefix(entry, "HOME=") {
			f.env[i] = "HOME=" + linkedHome
		}
	}
	linkedRoot := f.root + "-link"
	if err := os.Symlink(f.root, linkedRoot); err != nil {
		t.Fatal(err)
	}
	f.project = filepath.Join(linkedRoot, "project")
	f.env = append(f.env, "PWD="+f.project) // the shell's own, linked view of the folder
	f.up()
	data, err := os.ReadFile(filepath.Join(f.root, "project", ".teamup", "logs", "server.log"))
	if err != nil || !strings.Contains(string(data), "starting at") {
		t.Fatalf("the room wrote no log under linked folders: %v\n%s", err, data)
	}
	if out, errOut, code := f.run("check"); code != 0 {
		t.Fatalf("check exited %d\n%s\n%s", code, out, errOut)
	}
}

// Deleting a project whose files sit at odd modes still removes what Teamup
// made, keeps what it does not recognise and says so, and refuses a recognised
// path that is the wrong kind of thing.
func TestDeleteProjectWithOddModes(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.down()
	odd := []struct {
		rel  string
		mode os.FileMode
	}{{"project.json", 0o666}, {"toolchain.json", 0o444}, {"data/room.sqlite3", 0o666}, {"logs/server.log", 0o664}}
	for _, o := range odd {
		path := filepath.Join(f.teamup(), filepath.FromSlash(o.rel))
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("fixture precondition: %s must exist before the delete: %v", o.rel, err)
		}
		if err := os.Chmod(path, o.mode); err != nil {
			t.Fatal(err)
		}
		mustMode(t, path, o.mode)
	}
	unknown := filepath.Join(f.teamup(), "notes-of-mine.txt")
	if err := os.WriteFile(unknown, []byte("keep me\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("delete", "--yes")
	t.Logf("delete exited %d\n%s\n%s", code, out, errOut)
	if code != 0 {
		t.Fatalf("delete of a project with odd modes exited %d\n%s\n%s", code, out, errOut)
	}
	noOwnerWords(t, "delete", out+errOut)
	if data, err := os.ReadFile(unknown); err != nil || string(data) != "keep me\n" {
		t.Fatalf("the file Teamup does not recognise was not kept: %v %q", err, data)
	}
	if !strings.Contains(out+errOut, "notes-of-mine.txt") {
		t.Fatalf("delete did not say it kept notes-of-mine.txt:\n%s\n%s", out, errOut)
	}
	mustBeGone(t, filepath.Join(f.teamup(), "data", "room.sqlite3"), "the room database")
}

func TestDeleteRefusesWrongTypeInPlainWords(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.down()
	wrong := filepath.Join(f.teamup(), "toolchain.json")
	other := filepath.Join(f.root, "elsewhere.json")
	if err := os.Rename(wrong, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, wrong); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("delete", "--yes")
	t.Logf("delete exited %d\n%s\n%s", code, out, errOut)
	if code == 0 {
		t.Fatalf("delete accepted a recognised file that is a link:\n%s\n%s", out, errOut)
	}
	if !strings.Contains(out+errOut, "toolchain.json") {
		t.Fatalf("the refusal does not name the item:\n%s\n%s", out, errOut)
	}
	noOwnerWords(t, "delete refusal", out+errOut)
	if _, err := os.Lstat(filepath.Join(f.teamup(), "project.json")); err != nil {
		t.Fatalf("a refused delete removed project.json: %v", err)
	}
}

// Links in what the person chose are followed: a linked plugin folder, a member
// that is a link to a file, and a linked core program install from their
// targets; a member whose link leads nowhere is refused, naming the path.
func TestChosenSourcesThroughLinks(t *testing.T) {
	t.Run("linked plugin folder", func(t *testing.T) {
		f := newFixture(t)
		bundle, entry := f.sessionManagerBundle()
		linked := filepath.Join(f.root, "plugin-link")
		if err := os.Symlink(bundle, linked); err != nil {
			t.Fatal(err)
		}
		out, err := entryOut(f, entry, "install", linked)
		if err != nil {
			t.Fatalf("install through a linked plugin folder failed: %v\n%s", err, out)
		}
		noOwnerWords(t, "install", out)
		f.up()
		f.must("plugin", "enable", sessionManagerID, "--json")
		hostListed(f, f.operator())
	})
	t.Run("member that links to a file", func(t *testing.T) {
		f := newFixture(t)
		bundle, entry := f.sessionManagerBundle()
		notices := filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")
		elsewhere := filepath.Join(f.root, "notices-of-mine.txt")
		if err := os.Rename(notices, elsewhere); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, notices); err != nil {
			t.Fatal(err)
		}
		out, err := entryOut(f, entry, "install", bundle)
		if err != nil {
			t.Fatalf("install with a linked member failed: %v\n%s", err, out)
		}
		noOwnerWords(t, "install", out)
		var installed string
		_ = filepath.WalkDir(filepath.Join(f.teamup(), "programs", "plugins"), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == "THIRD_PARTY_NOTICES.txt" {
				installed = path
			}
			return nil
		})
		want, _ := os.ReadFile(elsewhere)
		if got, err := os.ReadFile(installed); installed == "" || err != nil || !bytes.Equal(got, want) {
			t.Fatalf("the member was not copied from its target: %q %v", installed, err)
		}
	})
	// The manifest and the program it names are members too: each installs from
	// its target when it is the person's link, and the installed copy matches it.
	for _, member := range []string{"manifest.json", "teamup-session-manager"} {
		t.Run("the "+member+" member links to a file", func(t *testing.T) {
			f := newFixture(t)
			bundle, entry := f.sessionManagerBundle()
			own := filepath.Join(bundle, member)
			elsewhere := filepath.Join(f.root, "my-"+member)
			if err := os.Rename(own, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, own); err != nil {
				t.Fatal(err)
			}
			out, err := entryOut(f, entry, "install", bundle)
			if err != nil {
				t.Fatalf("install with the %s linked failed: %v\n%s", member, err, out)
			}
			noOwnerWords(t, "install", out)
			want, err := os.ReadFile(elsewhere)
			if err != nil {
				t.Fatal(err)
			}
			installed := filepath.Join(installedBundleDir(t, f), member)
			if info, err := os.Lstat(installed); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("the installed %s is not an ordinary file (the target was not copied in): %v %v", member, info, err)
			}
			got, err := os.ReadFile(installed)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("the installed %s is not its target's content: %v", member, err)
			}
			f.up()
			f.must("plugin", "enable", sessionManagerID, "--json")
			hostListed(f, f.operator())
		})
	}
	t.Run("linked core program", func(t *testing.T) {
		f := newFixture(t)
		_, entry := f.sessionManagerBundle()
		program := filepath.Join(f.root, "my-core")
		if data, err := os.ReadFile(binary); err != nil || os.WriteFile(program, data, 0o755) != nil {
			t.Fatalf("copy the core program: %v", err)
		}
		linked := filepath.Join(f.root, "core-link")
		if err := os.Symlink(program, linked); err != nil {
			t.Fatal(err)
		}
		out, err := entryOut(f, entry, "install", linked)
		if err != nil {
			t.Fatalf("install of a linked core program failed: %v\n%s", err, out)
		}
		noOwnerWords(t, "install", out)
		f.up()
	})
	t.Run("member whose link leads nowhere", func(t *testing.T) {
		f := newFixture(t)
		bundle, entry := f.sessionManagerBundle()
		notices := filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")
		if err := os.Remove(notices); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.root, "nothing-here"), notices); err != nil {
			t.Fatal(err)
		}
		out, err := entryOut(f, entry, "install", bundle)
		if err == nil {
			t.Fatalf("a member that links to nothing was accepted:\n%s", out)
		}
		if !strings.Contains(out, "THIRD_PARTY_NOTICES.txt") {
			t.Fatalf("the refusal does not name the member:\n%s", out)
		}
		noOwnerWords(t, "refusal", out)
		t.Logf("refused: %s", out)
	})
}

// Deleting a project does not look at the core program's bytes: one that no
// longer matches its recorded digest does not stop the delete.
func TestDeleteWithCoreDifferentFromItsPin(t *testing.T) {
	f := newFixture(t)
	f.up()
	f.down()
	record := filepath.Join(f.teamup(), "toolchain.json")
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	core, _ := doc["core"].(map[string]any)
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	changed := 0
	for key, value := range core {
		if text, ok := value.(string); ok && digest.MatchString(text) {
			core[key] = strings.Repeat("0", 64)
			changed++
		}
	}
	if changed == 0 {
		t.Fatalf("fixture precondition: toolchain.json records no core digest:\n%s", data)
	}
	edited, _ := json.Marshal(doc)
	if err := os.WriteFile(record, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("delete", "--yes")
	if code != 0 {
		t.Fatalf("delete with a core that differs from its pin exited %d\n%s\n%s", code, out, errOut)
	}
	noOwnerWords(t, "delete", out+errOut)
	mustBeGone(t, filepath.Join(f.teamup(), "data", "room.sqlite3"), "the room database")
}

// A member whose links loop is refused in plain words naming it.
func TestChosenPluginMemberLinkLoopRefused(t *testing.T) {
	f := newFixture(t)
	bundle, entry := f.sessionManagerBundle()
	notices := filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt")
	loop := filepath.Join(bundle, "loop-b")
	if err := os.Remove(notices); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loop, notices); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(notices, loop); err != nil {
		t.Fatal(err)
	}
	out, err := entryOut(f, entry, "install", bundle)
	if err == nil {
		t.Fatalf("a member whose links loop was accepted:\n%s", out)
	}
	if !strings.Contains(out, "THIRD_PARTY_NOTICES.txt") {
		t.Fatalf("the refusal does not name the member:\n%s", out)
	}
	noOwnerWords(t, "refusal", out)
	t.Logf("refused: %s", out)
}

// Reinstalling over edited files puts the package's files back, and a program
// the person hard-linked to a file outside the bundle keeps that file's mode.
func TestSameVersionReinstallKeepsOutsideHardLinkMode(t *testing.T) {
	f := newFixture(t)
	bundle, entry := f.sessionManagerBundle()
	if out, err := entryOut(f, entry, "install", bundle); err != nil {
		t.Fatalf("fixture precondition: first install: %v\n%s", err, out)
	}
	var program string
	_ = filepath.WalkDir(filepath.Join(f.teamup(), "programs", "plugins"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "teamup-session-manager" {
			program = path
		}
		return nil
	})
	if program == "" {
		t.Fatal("fixture precondition: the installed plugin has no program")
	}
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	// The person's own file has bytes of its own, not the package's.
	mine := append(append([]byte(nil), data...), []byte("\n# the person's own build\n")...)
	outside := filepath.Join(f.root, "my-own-copy")
	if err := os.WriteFile(outside, mine, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, program); err != nil {
		t.Fatal(err)
	}
	linkedBefore, err1 := os.Stat(program)
	outsideBefore, err2 := os.Stat(outside)
	if err1 != nil || err2 != nil || !os.SameFile(linkedBefore, outsideBefore) || bytes.Equal(mine, data) {
		t.Fatalf("fixture precondition: the installed program and the person's file are one file with other bytes: %v %v", err1, err2)
	}
	out, err := entryOut(f, entry, "install", bundle)
	if err != nil {
		t.Fatalf("reinstall over a hard-linked program failed: %v\n%s", err, out)
	}
	noOwnerWords(t, "reinstall", out)
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("the person's own file changed mode: %v %v", info, err)
	}
	if got, err := os.ReadFile(outside); err != nil || !bytes.Equal(got, mine) {
		t.Fatalf("the person's own file was changed by the reinstall: %v", err)
	}
	restored, err := os.Stat(program)
	if err != nil || os.SameFile(restored, info) {
		t.Fatalf("the program is still the person's file, not a copy of the package's: %v", err)
	}
	if got, err := os.ReadFile(program); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the program is not the package's: %v", err)
	}
}

// Deleting a project still works when an installed plugin's file was edited or
// its mode changed by hand.
func TestDeleteWithEditedPluginFiles(t *testing.T) {
	f := newFixture(t)
	bundle, entry := f.sessionManagerBundle()
	if out, err := entryOut(f, entry, "install", bundle); err != nil {
		t.Fatalf("fixture precondition: install: %v\n%s", err, out)
	}
	f.up()
	f.down()
	edited := 0
	if err := filepath.WalkDir(filepath.Join(f.teamup(), "programs", "plugins"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		switch d.Name() {
		case "THIRD_PARTY_NOTICES.txt":
			if err := os.Chmod(path, 0o666); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte("edited by hand\n"), 0o666); err != nil {
				return err
			}
			edited++
		case "manifest.json":
			if err := os.Chmod(path, 0o600); err != nil {
				return err
			}
			edited++
		}
		return nil
	}); err != nil {
		t.Fatalf("fixture precondition: edit the installed plugin files: %v", err)
	}
	if edited < 2 {
		t.Fatalf("fixture precondition: edited %d plugin files", edited)
	}
	out, errOut, code := f.run("delete", "--yes")
	if code != 0 {
		t.Fatalf("delete with edited plugin files exited %d\n%s\n%s", code, out, errOut)
	}
	noOwnerWords(t, "delete", out+errOut)
	mustBeGone(t, filepath.Join(f.teamup(), "programs", "plugins"), "the plugins folder")
}

func mustMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != want {
		t.Fatalf("fixture precondition: %s is %v (%v), want mode %v", path, info, err, want)
	}
}

func mustBeGone(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s was not removed (%s): %v", what, path, err)
	}
}

// installedBundleDir is the selected copy of the installed plugin.
func installedBundleDir(t *testing.T, f *fixture) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(filepath.Join(f.teamup(), "programs", "plugins"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "manifest.json" && !strings.Contains(path, ".install-") {
			found = filepath.Dir(path)
		}
		return nil
	})
	if found == "" {
		t.Fatal("fixture precondition: the installed plugin has no bundle folder")
	}
	return found
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm()|0o600)
	}); err != nil {
		t.Fatalf("fixture precondition: copy %s: %v", from, err)
	}
}

// unlockTree makes every folder and file under root writable by the person, so
// a test can take a read-only installed copy apart.
func unlockTree(t *testing.T, root string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.Chmod(path, info.Mode().Perm()|0o700)
	}); err != nil {
		t.Fatalf("fixture precondition: unlock %s: %v", root, err)
	}
}

// A same-version reinstall that was interrupted is finished by the next
// install, from the states the installer itself leaves: the bundle folder
// gone with its complete stage beside it, or the bundle folder partly removed.
func TestInterruptedReinstallIsRecovered(t *testing.T) {
	for _, state := range []string{"bundle folder removed, complete stage beside it", "bundle folder partly removed"} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t)
			bundle, entry := f.sessionManagerBundle()
			if out, err := entryOut(f, entry, "install", bundle); err != nil {
				t.Fatalf("fixture precondition: first install: %v\n%s", err, out)
			}
			final := installedBundleDir(t, f)
			stage := filepath.Join(f.teamup(), "programs", "plugins", ".install-"+filepath.Base(final))
			unlockTree(t, final)
			switch state {
			case "bundle folder partly removed":
				for _, name := range []string{"THIRD_PARTY_NOTICES.txt", "teamup-session-manager"} {
					if err := os.Remove(filepath.Join(final, name)); err != nil {
						t.Fatalf("fixture precondition: remove %s: %v", name, err)
					}
				}
			default:
				copyTree(t, final, stage)
				if err := os.RemoveAll(final); err != nil {
					t.Fatalf("fixture precondition: remove the bundle folder: %v", err)
				}
				mustBeGone(t, final, "the bundle folder (set up by the test)")
			}
			out, err := entryOut(f, entry, "install", bundle)
			if err != nil {
				t.Fatalf("the retried install did not recover (%s): %v\n%s", state, err, out)
			}
			noOwnerWords(t, "retried install", out)
			want, err := os.ReadFile(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"))
			if got, gerr := os.ReadFile(filepath.Join(final, "THIRD_PARTY_NOTICES.txt")); err != nil || gerr != nil || !bytes.Equal(got, want) {
				t.Fatalf("the plugin's files are not the package's after the retry: %v %v", err, gerr)
			}
			if _, err := os.Stat(filepath.Join(final, "teamup-session-manager")); err != nil {
				t.Fatalf("the plugin's program is missing after the retry: %v", err)
			}
			mustBeGone(t, stage, "the stage")
			f.up()
			f.must("plugin", "enable", sessionManagerID, "--json")
			hostListed(f, f.operator())
		})
	}
}

// As the person's own user (a user namespace where they are root), an
// entrypoint at 0655 installs; an unrelated link in the folder changes nothing.
func TestEntrypointAt0655InstallsWithAnUnrelatedLink(t *testing.T) {
	if err := exec.Command("unshare", "-U", "--map-root-user", "true").Run(); err != nil {
		t.Skipf("user namespaces are not available here: %v", err)
	}
	for _, withLink := range []bool{false, true} {
		name := "no link"
		if withLink {
			name = "unrelated link"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			bundle, entry := f.sessionManagerBundle()
			program := filepath.Join(bundle, "teamup-session-manager")
			if err := os.Chmod(program, 0o655); err != nil {
				t.Fatal(err)
			}
			mustMode(t, program, 0o655)
			if withLink {
				if err := os.Symlink(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), filepath.Join(bundle, "LICENSE")); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("unshare", "-U", "--map-root-user", entry, "install", bundle)
			cmd.Dir, cmd.Env = f.project, f.env
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("install with a 0655 entrypoint (%s) failed: %v\n%s", name, err, out.String())
			}
			noOwnerWords(t, "install", out.String())
		})
	}
}

// An unrelated link in a plugin folder does not change what is installed: the
// same built bundle, with a LICENSE that is a regular file or the same file
// reached through a link at the same place, installs as the same bundle (the
// same digest folder), whatever execute bits the other members carry. The
// bundle is built once; only the LICENSE path changes between the two installs,
// each into its own project.
func TestUnrelatedLinkDoesNotChangeBundleIdentity(t *testing.T) {
	first := newFixture(t)
	bundle, entry := first.sessionManagerBundle()
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		if err := os.Chmod(filepath.Join(bundle, name), 0o650); err != nil {
			t.Fatal(err)
		}
		mustMode(t, filepath.Join(bundle, name), 0o650)
	}
	license := filepath.Join(bundle, "LICENSE")
	if err := os.WriteFile(license, []byte("the person's license text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := entryOut(first, entry, "install", bundle); err != nil {
		t.Fatalf("install with LICENSE as a regular file failed: %v\n%s", err, out)
	}
	plain := filepath.Base(installedBundleDir(t, first))

	mine := filepath.Join(first.root, "license-of-mine")
	if err := os.Rename(license, mine); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mine, license); err != nil {
		t.Fatal(err)
	}
	second := newFixture(t)
	if out, err := entryOut(second, entry, "install", bundle); err != nil {
		t.Fatalf("install with LICENSE as a link failed: %v\n%s", err, out)
	}
	linked := filepath.Base(installedBundleDir(t, second))
	if plain != linked {
		t.Fatalf("a link to the same LICENSE changed the installed bundle's digest: %s as a regular file, %s as a link", plain, linked)
	}
}

// A manifest that is not an ordinary small file (a named pipe, a link to one,
// or one far too large) is refused promptly, in the same words, whether or not
// the folder also holds an unrelated link.
func TestNonRegularManifestRefusedPromptlyWithAndWithoutLink(t *testing.T) {
	for _, kind := range []string{"named pipe", "link to a named pipe", "oversized file"} {
		t.Run(kind, func(t *testing.T) {
			want := "plugin manifest is not a regular file"
			if kind == "oversized file" {
				want = "plugin manifest size must be between 1 and 262144 bytes"
			}
			refusal := func(withLink bool) (string, time.Duration) {
				f := newFixture(t)
				bundle, entry := f.sessionManagerBundle()
				manifest := filepath.Join(bundle, "manifest.json")
				if err := os.Remove(manifest); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "named pipe":
					if err := syscall.Mkfifo(manifest, 0o644); err != nil {
						t.Fatalf("fixture precondition: make a named pipe: %v", err)
					}
				case "link to a named pipe":
					pipe := filepath.Join(f.root, "manifest-pipe")
					if err := syscall.Mkfifo(pipe, 0o644); err != nil {
						t.Fatalf("fixture precondition: make a named pipe: %v", err)
					}
					if err := os.Symlink(pipe, manifest); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.WriteFile(manifest, bytes.Repeat([]byte(" "), 16<<20), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if withLink {
					if err := os.Symlink(filepath.Join(bundle, "THIRD_PARTY_NOTICES.txt"), filepath.Join(bundle, "LICENSE")); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, entry, "install", bundle)
				cmd.Dir, cmd.Env = f.project, f.env
				var out bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &out
				start := time.Now()
				err := cmd.Run()
				took := time.Since(start)
				if ctx.Err() != nil {
					t.Fatalf("install of a folder with a %s manifest (link %v) did not finish within 20 s:\n%s", kind, withLink, out.String())
				}
				if err == nil {
					t.Fatalf("a %s manifest was accepted (link %v):\n%s", kind, withLink, out.String())
				}
				if !strings.Contains(out.String(), want) {
					t.Fatalf("a %s manifest (link %v) was refused, but not for the manifest (want %q):\n%s", kind, withLink, want, out.String())
				}
				return out.String(), took
			}
			plain, plainTook := refusal(false)
			linked, linkedTook := refusal(true)
			t.Logf("without a link (%s): %s", plainTook, plain)
			t.Logf("with a link (%s): %s", linkedTook, linked)
			if linkedTook > 10*time.Second {
				t.Fatalf("the refusal with an unrelated link took %s", linkedTook)
			}
			// The two projects have different folder names, so compare the words, not the paths.
			norm := func(text string) string {
				return strings.Join(strings.Fields(regexp.MustCompile(`/\S*`).ReplaceAllString(text, "<path>")), " ")
			}
			if norm(plain) != norm(linked) {
				t.Fatalf("the refusal differs with an unrelated link:\nwithout: %s\nwith:    %s", plain, linked)
			}
			noOwnerWords(t, "refusal", linked)
		})
	}
}
