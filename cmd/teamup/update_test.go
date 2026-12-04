package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestUpdateUsage(t *testing.T) {
	for _, args := range [][]string{{"--channel"}, {"--channel", "beta"}, {"--channel", "stable", "--channel", "nightly"}, {"x"}} {
		err := runUpdate(args)
		if err == nil || !strings.Contains(err.Error(), "usage") && !strings.Contains(err.Error(), "--channel must be stable or nightly") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := runUpdate([]string{"--channel", "beta"}); err == nil || err.Error() != "--channel must be stable or nightly" {
		t.Fatalf("bad channel: %v", err)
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
// a newer nightly; update follows, records and leaves the channel.
func TestUpdateBothChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping release builds")
	}
	work := t.TempDir()
	platform := packageacquire.Platform()
	const stable, nightly = "0.1.0", "0.1.1-nightly.202612060600"
	files := map[string][]byte{}
	sums := map[string]string{}
	for _, version := range []string{stable, nightly} {
		for _, part := range []struct{ pkg, binary, archive string }{{"./cmd/teamup", "teamup", "teamup"}, {"./cmd/teamup-core", "teamup-core", "teamup-core"}} {
			built := filepath.Join(work, part.binary+"-"+version)
			buildVersioned(t, part.pkg, built, version)
			name := part.archive + "_" + version + "_" + platform + ".tar.gz"
			files[name] = tarGz(t, built, part.binary)
			digest := sha256.Sum256(files[name])
			sums[version] += hex.EncodeToString(digest[:]) + "  " + name + "\n"
		}
	}
	var server *httptest.Server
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
			_ = json.NewEncoder(w).Encode([]any{release("nightly", true, nightly), release("v0.1.0", false, stable)})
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
	t.Setenv("HOME", home)
	oldVersion := installedManagerVersion
	t.Cleanup(func() { installedManagerVersion = oldVersion })
	installedManagerVersion = func() string {
		out, err := exec.Command(filepath.Join(home, ".local", "bin", "teamup"), "version", "--json").Output()
		if err != nil {
			return "none"
		}
		var info struct {
			Manager struct {
				Version string `json:"version"`
			} `json:"manager"`
		}
		_ = json.Unmarshal(out, &info)
		return info.Manager.Version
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
	step("", "", "teamup: none → "+stable, "core: none → "+stable)
	step("", "", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")
	step("nightly", "nightly", "teamup: "+stable+" → "+nightly, "core: "+stable+" → "+nightly)
	step("", "nightly", "teamup: up to date ("+nightly+")", "core: up to date ("+nightly+")")
	step("stable", "stable", "teamup: "+nightly+" → "+stable, "core: "+nightly+" → "+stable)
	step("stable", "stable", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")
}
