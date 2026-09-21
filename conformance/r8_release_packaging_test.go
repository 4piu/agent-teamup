//go:build linux

package conformance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type releaseVersion struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
}

type releaseArchive struct {
	data   []byte
	binary []byte
	header tar.Header
}

type releaseServerStatus struct {
	ProjectID string `json:"project_id"`
	State     string `json:"state"`
	PID       int    `json:"pid"`
}

func TestR8BaseReleaseIsReproducible(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping deterministic release builds")
	}

	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	commit := gitOutputAt(t, repository, "rev-parse", "HEAD")
	epochText := gitOutputAt(t, repository, "show", "-s", "--format=%ct", "HEAD")
	epoch, err := strconv.ParseInt(epochText, 10, 64)
	if err != nil {
		t.Fatalf("parse commit epoch %q: %v", epochText, err)
	}

	const version = "0.0.0-conformance"
	first := buildReleaseFromExport(t, repository, version, commit, epochText)
	second := buildReleaseFromExport(t, repository, version, commit, epochText)

	if !bytes.Equal(first.data, second.data) {
		t.Fatal("identical release inputs produced different archive bytes")
	}
	if !bytes.Equal(first.binary, second.binary) {
		t.Fatal("identical release inputs produced different executable bytes")
	}
	if first.header.Name != "teamup" || first.header.Typeflag != tar.TypeReg {
		t.Fatalf("archive entry = %q type %d, want regular file teamup", first.header.Name, first.header.Typeflag)
	}
	if first.header.Mode != 0o755 || first.header.Uid != 0 || first.header.Gid != 0 {
		t.Fatalf("archive metadata mode=%#o uid=%d gid=%d", first.header.Mode, first.header.Uid, first.header.Gid)
	}
	if first.header.ModTime.Unix() != epoch {
		t.Fatalf("archive mtime=%d, want %d", first.header.ModTime.Unix(), epoch)
	}

	binaryPath := filepath.Join(t.TempDir(), "teamup")
	if err := os.WriteFile(binaryPath, first.binary, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binaryPath, "version", "--json")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("release version command: %v\n%s", err, output)
	}
	var got releaseVersion
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatalf("decode release version: %v\n%s", err, output)
	}
	want := releaseVersion{
		Name:      "teamup",
		Version:   version,
		Commit:    commit,
		BuildTime: time.Unix(epoch, 0).UTC().Format(time.RFC3339),
	}
	if got != want {
		t.Fatalf("release version = %#v, want %#v", got, want)
	}
	noticeCommand := exec.Command(binaryPath, "licenses")
	noticeOutput, err := noticeCommand.Output()
	if err != nil {
		t.Fatalf("release licenses command: %v", err)
	}
	wantNotices, err := os.ReadFile(filepath.Join(repository, "internal", "notices", "THIRD_PARTY_NOTICES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(noticeOutput, wantNotices) {
		t.Fatal("release executable did not embed the current third-party notice inventory")
	}
}

func TestR8RootlessInstallUpgradeAndUninstall(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping release install and upgrade fixture")
	}

	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	commit := gitOutputAt(t, repository, "rev-parse", "HEAD")
	epoch := gitOutputAt(t, repository, "show", "-s", "--format=%ct", "HEAD")
	releaseRoot := t.TempDir()
	const versionOne = "0.0.1-conformance"
	const versionTwo = "0.0.2-conformance"
	firstRelease := filepath.Join(releaseRoot, "v"+versionOne)
	secondRelease := filepath.Join(releaseRoot, "v"+versionTwo)
	buildReleaseInto(t, repository, versionOne, commit, epoch, firstRelease)
	buildReleaseInto(t, repository, versionTwo, commit, epoch, secondRelease)

	releaseHTTP := httptest.NewServer(http.FileServer(http.Dir(releaseRoot)))
	defer releaseHTTP.Close()

	root, err := os.MkdirTemp("", "tu-r8-install-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "home")
	installDirectory := filepath.Join(home, ".local", "bin")
	config := filepath.Join(root, "config")
	data := filepath.Join(root, "data")
	cache := filepath.Join(root, "cache")
	runtimeDirectory := filepath.Join(root, "runtime")
	temporary := filepath.Join(root, "tmp")
	project := filepath.Join(root, "project")
	for _, directory := range []string{home, config, data, cache, runtimeDirectory, temporary, project} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	environment := releaseEnvironment(os.Environ(),
		"HOME="+home,
		"TEAMUP_INSTALL_DIR="+installDirectory,
		"TEAMUP_RELEASE_BASE_URL="+releaseHTTP.URL,
		"TMPDIR="+temporary,
		"XDG_CACHE_HOME="+cache,
		"XDG_CONFIG_HOME="+config,
		"XDG_DATA_HOME="+data,
		"XDG_RUNTIME_DIR="+runtimeDirectory,
	)
	installer := filepath.Join(repository, "scripts", "install.sh")
	target := filepath.Join(installDirectory, "teamup")

	runReleaseCommand(t, installer, repository, environment, "install", versionOne)
	firstBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	firstMode, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if firstMode.Mode().Perm() != 0o755 {
		t.Fatalf("installed mode = %#o, want 0755", firstMode.Mode().Perm())
	}
	runReleaseCommand(t, installer, repository, environment, "install", versionOne)
	reinstalled, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, reinstalled) {
		t.Fatal("same-version reinstall changed executable bytes")
	}
	assertInstallDirectoryOnlyTeamup(t, installDirectory)

	corruptArchive := filepath.Join(secondRelease, fmt.Sprintf("teamup_%s_linux_amd64.tar.gz", versionTwo))
	validSecondArchive, err := os.ReadFile(corruptArchive)
	if err != nil {
		t.Fatal(err)
	}
	corrupted := append([]byte(nil), validSecondArchive...)
	corrupted[len(corrupted)/2] ^= 1
	if err := os.WriteFile(corruptArchive, corrupted, 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := releaseCommand(installer, repository, environment, "install", versionTwo); err == nil {
		t.Fatalf("corrupt release unexpectedly installed:\n%s", output)
	}
	afterCorruption, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, afterCorruption) {
		t.Fatal("checksum failure changed the installed executable")
	}
	if err := os.WriteFile(corruptArchive, validSecondArchive, 0o600); err != nil {
		t.Fatal(err)
	}
	assertNoInstallerStage(t, installDirectory)

	runReleaseCommand(t, target, project, environment, "init")
	runReleaseCommand(t, target, project, environment, "server", "up", "-d")
	t.Cleanup(func() {
		if _, err := os.Stat(target); err == nil {
			_, _ = releaseCommand(target, project, environment, "server", "down", "--force")
		}
	})
	oldStatus := readReleaseServerStatus(t, target, project, environment)
	channelsBefore := runReleaseCommand(t, target, project, environment, "chat", "channels", "--json")
	if !bytes.Contains(channelsBefore, []byte(`"name":"global"`)) {
		t.Fatalf("initialized project omitted global channel: %s", channelsBefore)
	}

	runReleaseCommand(t, installer, repository, environment, "install", versionTwo)
	upgradedBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(firstBytes, upgradedBytes) {
		t.Fatal("explicit upgrade did not replace executable bytes")
	}
	stillRunning := readReleaseServerStatus(t, target, project, environment)
	if stillRunning.PID != oldStatus.PID || stillRunning.ProjectID != oldStatus.ProjectID {
		t.Fatalf("running server changed during atomic upgrade: before=%#v after=%#v", oldStatus, stillRunning)
	}
	channelsAfter := runReleaseCommand(t, target, project, environment, "chat", "channels", "--json")
	if !bytes.Equal(channelsBefore, channelsAfter) {
		t.Fatalf("upgraded CLI changed project channel data:\nbefore=%s\nafter=%s", channelsBefore, channelsAfter)
	}
	runReleaseCommand(t, installer, repository, environment, "install", versionOne)
	downgradedBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, downgradedBytes) {
		t.Fatal("explicit downgrade did not restore the selected executable")
	}
	runReleaseCommand(t, installer, repository, environment, "install", versionTwo)
	assertInstallDirectoryOnlyTeamup(t, installDirectory)

	runReleaseCommand(t, target, project, environment, "server", "down")
	runReleaseCommand(t, target, project, environment, "server", "up", "-d")
	newStatus := readReleaseServerStatus(t, target, project, environment)
	serverExecutable := filepath.Join("/proc", strconv.Itoa(newStatus.PID), "exe")
	serverVersion := runReleaseCommand(t, serverExecutable, project, environment, "version", "--json")
	if !bytes.Contains(serverVersion, []byte(`"version":"`+versionTwo+`"`)) {
		t.Fatalf("restarted server executable has wrong version: %s", serverVersion)
	}
	runReleaseCommand(t, target, project, environment, "server", "down")
	bindingPath := filepath.Join(project, ".teamup", "project.json")
	bindingBeforeUninstall, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatal(err)
	}

	preserved := []string{
		filepath.Join(config, "keep-config"),
		filepath.Join(data, "keep-data"),
		filepath.Join(cache, "keep-cache"),
		filepath.Join(home, "external-credential"),
		filepath.Join(project, "user-file"),
	}
	for _, path := range preserved {
		if err := os.WriteFile(path, []byte("preserve\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runReleaseCommand(t, installer, repository, environment, "uninstall")
	runReleaseCommand(t, installer, repository, environment, "uninstall")
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("uninstall left target: %v", err)
	}
	bindingAfterUninstall, err := os.ReadFile(bindingPath)
	if err != nil || !bytes.Equal(bindingBeforeUninstall, bindingAfterUninstall) {
		t.Fatalf("uninstall changed project binding: data=%q err=%v", bindingAfterUninstall, err)
	}
	for _, path := range preserved {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "preserve\n" {
			t.Fatalf("uninstall changed preserved file %s: data=%q err=%v", path, data, err)
		}
	}
	t.Run("unsafe targets", func(t *testing.T) {
		testUnsafeInstallTargets(t, installer, repository, environment, releaseHTTP.URL, versionOne, root)
	})
}

func buildReleaseFromExport(t *testing.T, repository, version, commit, epoch string) releaseArchive {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	buildReleaseInto(t, repository, version, commit, epoch, output)

	name := fmt.Sprintf("teamup_%s_linux_amd64.tar.gz", version)
	archivePath := filepath.Join(output, name)
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	checksum, err := os.ReadFile(filepath.Join(output, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(checksum))
	if len(fields) != 2 || fields[1] != name {
		t.Fatalf("checksum record = %q", checksum)
	}
	sum := sha256.Sum256(data)
	if fields[0] != hex.EncodeToString(sum[:]) {
		t.Fatalf("checksum = %q, want %x", fields[0], sum)
	}
	mutated := append([]byte(nil), data...)
	mutated[len(mutated)/2] ^= 1
	mutatedSum := sha256.Sum256(mutated)
	if fields[0] == hex.EncodeToString(mutatedSum[:]) {
		t.Fatal("checksum accepted a mutated archive")
	}

	gzipReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tarReader := tar.NewReader(gzipReader)
	header, err := tarReader.Next()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := io.ReadAll(tarReader)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := tarReader.Next(); err != io.EOF {
		t.Fatalf("archive has an extra entry %#v or error %v", next, err)
	}
	if err := gzipReader.Close(); err != nil {
		t.Fatal(err)
	}

	return releaseArchive{data: data, binary: binary, header: *header}
}

func buildReleaseInto(t *testing.T, repository, version, commit, epoch, output string) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}

	archive := exec.Command("git", "-C", repository, "archive", "--format=tar", "HEAD")
	extractor := exec.Command("tar", "-xf", "-", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	extractor.Stdin = pipe
	var archiveError, extractorError bytes.Buffer
	archive.Stderr = &archiveError
	extractor.Stderr = &extractorError
	if err := extractor.Start(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Start(); err != nil {
		_ = extractor.Process.Kill()
		_ = extractor.Wait()
		t.Fatal(err)
	}
	archiveErr := archive.Wait()
	extractorErr := extractor.Wait()
	if archiveErr != nil || extractorErr != nil {
		t.Fatalf("export source: git=%v (%s), tar=%v (%s)", archiveErr, archiveError.String(), extractorErr, extractorError.String())
	}

	builder := exec.Command(filepath.Join(source, "scripts", "build-release.sh"), version, commit, epoch, output)
	builder.Dir = source
	builder.Env = releaseBuilderEnvironment(os.Environ(), os.Getenv("TEAMUP_RELEASE_STRICT_TOOLCHAIN") == "1")
	if output, err := builder.CombinedOutput(); err != nil {
		t.Fatalf("build release: %v\n%s", err, output)
	}
}

func releaseBuilderEnvironment(source []string, strict bool) []string {
	result := make([]string, 0, len(source)+1)
	for _, value := range source {
		name, _, _ := strings.Cut(value, "=")
		if name == "TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH" || name == "TEAMUP_RELEASE_STRICT_TOOLCHAIN" {
			continue
		}
		result = append(result, value)
	}
	if !strict {
		result = append(result, "TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1")
	}
	return result
}

func TestR8ReleaseBuilderEnvironmentToolchainPolicy(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=stale",
		"TEAMUP_RELEASE_STRICT_TOOLCHAIN=1",
	}
	strict := releaseBuilderEnvironment(base, true)
	if strings.Contains(strings.Join(strict, "\n"), "TEAMUP_RELEASE_") {
		t.Fatalf("strict builder environment retained release controls: %q", strict)
	}
	local := releaseBuilderEnvironment(base, false)
	if got := strings.Count(strings.Join(local, "\n"), "TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1"); got != 1 {
		t.Fatalf("local builder override count = %d, want 1: %q", got, local)
	}
}

func releaseEnvironment(source []string, replacements ...string) []string {
	selected := make(map[string]string, len(replacements))
	for _, replacement := range replacements {
		name, _, _ := strings.Cut(replacement, "=")
		selected[name] = replacement
	}
	result := make([]string, 0, len(source)+len(replacements))
	for _, value := range source {
		name, _, _ := strings.Cut(value, "=")
		if _, replaced := selected[name]; !replaced {
			result = append(result, value)
		}
	}
	return append(result, replacements...)
}

func releaseCommand(executable, directory string, environment []string, args ...string) ([]byte, error) {
	command := exec.Command(executable, args...)
	command.Dir = directory
	command.Env = environment
	return command.CombinedOutput()
}

func runReleaseCommand(t *testing.T, executable, directory string, environment []string, args ...string) []byte {
	t.Helper()
	output, err := releaseCommand(executable, directory, environment, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", executable, strings.Join(args, " "), err, output)
	}
	return output
}

func readReleaseServerStatus(t *testing.T, executable, project string, environment []string) releaseServerStatus {
	t.Helper()
	output := runReleaseCommand(t, executable, project, environment, "server", "status", "--json")
	var status releaseServerStatus
	if err := json.Unmarshal(output, &status); err != nil {
		t.Fatalf("decode server status: %v\n%s", err, output)
	}
	if status.ProjectID == "" || status.State != "running" || status.PID <= 0 {
		t.Fatalf("incomplete running server status: %#v", status)
	}
	return status
}

func assertNoInstallerStage(t *testing.T, installDirectory string) {
	t.Helper()
	entries, err := os.ReadDir(installDirectory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".teamup.install.") {
			t.Fatalf("installer left staging file %s", filepath.Join(installDirectory, entry.Name()))
		}
	}
}

func assertInstallDirectoryOnlyTeamup(t *testing.T, installDirectory string) {
	t.Helper()
	entries, err := os.ReadDir(installDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "teamup" || entries[0].IsDir() {
		t.Fatalf("install directory entries = %#v, want only teamup", entries)
	}
}

func testUnsafeInstallTargets(t *testing.T, installer, repository string, baseEnvironment []string, releaseURL, version, root string) {
	t.Helper()
	tests := []struct {
		name  string
		setup func(*testing.T, string) []byte
		check func(*testing.T, string, []byte)
	}{
		{
			name: "symlink",
			setup: func(t *testing.T, target string) []byte {
				victim := filepath.Join(filepath.Dir(target), "victim")
				content := []byte("do not replace\n")
				if err := os.WriteFile(victim, content, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(victim, target); err != nil {
					t.Fatal(err)
				}
				return content
			},
			check: func(t *testing.T, target string, content []byte) {
				if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("symlink target changed: info=%v err=%v", info, err)
				}
				victim, err := os.Readlink(target)
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(victim)
				if err != nil || !bytes.Equal(got, content) {
					t.Fatalf("symlink victim changed: data=%q err=%v", got, err)
				}
			},
		},
		{
			name: "directory",
			setup: func(t *testing.T, target string) []byte {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
				return nil
			},
			check: func(t *testing.T, target string, _ []byte) {
				if info, err := os.Stat(target); err != nil || !info.IsDir() {
					t.Fatalf("directory target changed: info=%v err=%v", info, err)
				}
			},
		},
		{
			name: "non-teamup executable",
			setup: func(t *testing.T, target string) []byte {
				content := []byte("#!/bin/sh\nprintf 'not teamup\\n'\n")
				if err := os.WriteFile(target, content, 0o755); err != nil {
					t.Fatal(err)
				}
				return content
			},
			check: func(t *testing.T, target string, content []byte) {
				got, err := os.ReadFile(target)
				if err != nil || !bytes.Equal(got, content) {
					t.Fatalf("non-Teamup target changed: data=%q err=%v", got, err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			installDirectory := filepath.Join(root, "unsafe", strings.ReplaceAll(test.name, " ", "-"))
			if err := os.MkdirAll(installDirectory, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(installDirectory, "teamup")
			content := test.setup(t, target)
			environment := releaseEnvironment(baseEnvironment,
				"TEAMUP_INSTALL_DIR="+installDirectory,
				"TEAMUP_RELEASE_BASE_URL="+releaseURL,
			)
			if output, err := releaseCommand(installer, repository, environment, "install", version); err == nil {
				t.Fatalf("unsafe target install unexpectedly succeeded:\n%s", output)
			}
			test.check(t, target, content)
			if output, err := releaseCommand(installer, repository, environment, "uninstall"); err == nil {
				t.Fatalf("unsafe target uninstall unexpectedly succeeded:\n%s", output)
			}
			test.check(t, target, content)
		})
	}
}

func gitOutput(t *testing.T, args ...string) string {
	t.Helper()
	return gitOutputAt(t, "", args...)
}

func gitOutputAt(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}
