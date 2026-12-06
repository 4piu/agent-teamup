package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestUpdateUsage(t *testing.T) {
	for _, args := range [][]string{{"--channel"}, {"--channel", "beta"}, {"--channel", "stable", "--channel", "dev"}, {"x"}} {
		err := runUpdate(args)
		if err == nil || !strings.Contains(err.Error(), "usage") && !strings.Contains(err.Error(), "--channel must be stable or dev") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := runUpdate([]string{"--channel", "beta"}); err == nil || err.Error() != "--channel must be stable or dev" {
		t.Fatalf("bad channel: %v", err)
	}
}

func TestUpdateRejectsRetiredChannel(t *testing.T) {
	t.Chdir(t.TempDir())
	const retiredChannel = "night" + "ly"
	if err := runUpdate([]string{"--channel", retiredChannel}); err == nil || err.Error() != "--channel must be stable or dev" {
		t.Fatalf("retired channel: %v", err)
	}
}

// buildVersioned builds the teamup command or the core stamped with version.
func buildVersioned(t *testing.T, pkg, out, version string) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	module := "github.com/4piu/agent-teamup/internal/buildinfo"
	ldflags := fmt.Sprintf("-X %[1]s.Version=%[2]s -X %[1]s.Commit=%[3]s -X %[1]s.BuildTime=2026-12-04T00:00:00Z", module, version, strings.Repeat("a", 40))
	command := exec.Command("go", "build", "-ldflags", ldflags, "-o", out, pkg)
	command.Dir = repo
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, output)
	}
}

func tarGz(t *testing.T, path, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestUpdateBothChannels is AT-505 A-3: a fake release source serves v0.1.0 and
// a newer dev; update follows, records and leaves the channel.
func TestUpdateBothChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping release builds")
	}
	work := t.TempDir()
	platform := packageacquire.Platform()
	const stable, devVersion = "0.1.0", "0.1.1-dev.202612060600"
	files := map[string][]byte{}
	sums := map[string]string{}
	for _, version := range []string{stable, devVersion} {
		for _, part := range []struct{ pkg, binary, archive string }{{"./cmd/teamup", "teamup", "teamup"}, {"./cmd/teamup-core", "teamup-core", "teamup-core"}} {
			built := filepath.Join(work, toolchain.ProgramName(part.binary+"-"+version))
			buildVersioned(t, part.pkg, built, version)
			name := part.archive + "_" + version + "_" + platform + ".tar.gz"
			files[name] = tarGz(t, built, toolchain.ProgramName(part.binary))
			digest := sha256.Sum256(files[name])
			sums[version] += hex.EncodeToString(digest[:]) + "  " + name + "\n"
		}
	}
	var server *httptest.Server
	// A newer stable release whose command asset is really the old build
	// (so it reports another version) and whose core is sound.
	const broken = "0.1.2"
	failing := false
	built := filepath.Join(work, toolchain.ProgramName("teamup-core-"+broken))
	buildVersioned(t, "./cmd/teamup-core", built, broken)
	coreName := "teamup-core_" + broken + "_" + platform + ".tar.gz"
	managerName := "teamup_" + broken + "_" + platform + ".tar.gz"
	files[coreName] = tarGz(t, built, toolchain.ProgramName("teamup-core"))
	files[managerName] = files["teamup_"+stable+"_"+platform+".tar.gz"]
	for _, name := range []string{coreName, managerName} {
		digest := sha256.Sum256(files[name])
		sums[broken] += hex.EncodeToString(digest[:]) + "  " + name + "\n"
	}
	release := func(tag string, prerelease bool, version string) map[string]any {
		assets := []map[string]string{}
		for _, name := range []string{"teamup_" + version + "_" + platform + ".tar.gz", "teamup-core_" + version + "_" + platform + ".tar.gz"} {
			assets = append(assets, map[string]string{"name": name, "browser_download_url": server.URL + "/assets/" + name})
		}
		assets = append(assets, map[string]string{"name": "SHA256SUMS", "browser_download_url": server.URL + "/sums/" + version})
		return map[string]any{"tag_name": tag, "prerelease": prerelease, "assets": assets}
	}
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/releases":
			list := []any{release("dev", true, devVersion), release("v0.1.0", false, stable)}
			if failing {
				list = append(list, release("v"+broken, false, broken))
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			_, _ = w.Write(files[strings.TrimPrefix(r.URL.Path, "/assets/")])
		case strings.HasPrefix(r.URL.Path, "/sums/"):
			_, _ = fmt.Fprint(w, sums[strings.TrimPrefix(r.URL.Path, "/sums/")])
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	t.Setenv("TEAMUP_RELEASE_API_BASE", server.URL+"/releases")
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	if err := os.MkdirAll(localAppData, 0o700); err != nil {
		t.Fatal(err)
	}
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	step := func(channel, wantChannel string, want ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := updateProject(selected, channel, &stdout, &stderr); err != nil {
			t.Fatalf("update %q: %v\n%s%s", channel, err, stdout.String(), stderr.String())
		}
		if got := strings.Split(strings.TrimSpace(stdout.String()), "\n"); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("update %q output:\n%s\nwant %q", channel, stdout.String(), want)
		}
		doc, err := toolchain.Read(selected.Root)
		if err != nil || doc.Channel != wantChannel {
			t.Fatalf("channel %q (%v), want %q", doc.Channel, err, wantChannel)
		}
	}
	// The first update goes through the real command and the real standard
	// output: only the part lines may appear there, however much the core
	// install itself reports.
	t.Chdir(selected.Root)
	captured, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	realStdout := os.Stdout
	os.Stdout = captured
	runErr := runUpdate(nil)
	os.Stdout = realStdout
	if err := errors.Join(runErr, captured.Close()); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(captured.Name())
	if err != nil {
		t.Fatal(err)
	}
	if want := "teamup: none → " + stable + "\ncore: none → " + stable + "\n"; string(written) != want {
		t.Fatalf("standard output:\n%s\nwant:\n%s", written, want)
	}
	step("", "", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")
	step("dev", "dev", "teamup: "+stable+" → "+devVersion, "core: "+stable+" → "+devVersion)
	step("", "dev", "teamup: up to date ("+devVersion+")", "core: up to date ("+devVersion+")")
	step("stable", "stable", "teamup: "+devVersion+" → "+stable, "core: "+devVersion+" → "+stable)
	step("stable", "stable", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")

	// A part that fails is reported, leaves its file untouched and fails the
	// command, while the other parts still update.
	target, err := launcherPath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	failing = true
	var stdout, stderr bytes.Buffer
	if err := updateProject(selected, "", &stdout, &stderr); err == nil {
		t.Fatalf("a failed part must fail the update:\n%s%s", stdout.String(), stderr.String())
	}
	if !strings.HasPrefix(stderr.String(), "teamup: ") {
		t.Fatalf("failure not reported on stderr: %q", stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "core: "+stable+" → "+broken {
		t.Fatalf("core line missing: %q", stdout.String())
	}
	after, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a failed update changed the teamup command (%v)", err)
	}

	t.Run("running room exits 1", func(t *testing.T) {
		failing = false
		t.Setenv("PATH", filepath.Dir(target)+string(os.PathListSeparator)+os.Getenv("PATH"))
		paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		// The install guard checks the descriptor's process identity.
		descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, paths.ProjectID, paths.SocketPath, localruntime.StateReady)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(descriptor)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.DescriptorPath, raw, 0600); err != nil {
			t.Fatal(err)
		}

		errFile, err := os.CreateTemp(t.TempDir(), "stderr")
		if err != nil {
			t.Fatal(err)
		}
		defer errFile.Close()
		originalStderr := os.Stderr
		os.Stderr = errFile
		defer func() { os.Stderr = originalStderr }()
		code := runCommand([]string{"update", "--channel", "dev"})
		output, err := os.ReadFile(errFile.Name())
		if err != nil {
			t.Fatal(err)
		}
		const want = "core: project server is active; stop it before installing\nteamup: update did not finish\n"
		if string(output) != want {
			t.Fatalf("stderr = %q, want %q", output, want)
		}
		if code != 1 {
			t.Fatalf("running-room update exit = %d, want 1", code)
		}
		doc, err := toolchain.Read(selected.Root)
		if err != nil {
			t.Fatal(err)
		}
		if doc.Core.Version != broken {
			t.Fatalf("core changed to %q, want %q", doc.Core.Version, broken)
		}
		if got := installedManagerVersion(); got != devVersion {
			t.Fatalf("launcher version = %q, want %q", got, devVersion)
		}
	})
}
