//go:build linux

package conformance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

var requiredReleasePlatforms = []string{"linux_amd64", "darwin_arm64"}

type releaseAssets struct {
	output    string
	files     map[string][]byte
	checksums map[string]string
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
	platforms := releasePlatforms(t, repository)
	first := buildReleaseFromExport(t, repository, version, commit, epochText)
	second := buildReleaseFromExport(t, repository, version, commit, epochText)

	assertReleaseAssetsEqual(t, first, second)

	var manager, core []byte
	for _, platform := range platforms {
		for _, binary := range []string{"teamup", "teamup-core"} {
			archiveName := fmt.Sprintf("%s_%s_%s.tar.gz", binary, version, platform)
			checksum, ok := first.checksums[archiveName]
			if !ok {
				t.Fatalf("SHA256SUMS lacks %s", archiveName)
			}
			_, files, headers := readReleaseArchive(t, filepath.Join(first.output, archiveName), checksum)
			if len(files) != 1 || files[binary] == nil {
				t.Fatalf("%s file list = %v, want only %s", archiveName, headers, binary)
			}
			header, ok := headers[binary]
			if !ok || header.Typeflag != tar.TypeReg {
				t.Fatalf("%s lacks regular file %s", archiveName, binary)
			}
			if header.Mode != 0o755 || header.Uid != 0 || header.Gid != 0 {
				t.Fatalf("%s metadata mode=%#o uid=%d gid=%d", archiveName, header.Mode, header.Uid, header.Gid)
			}
			if header.ModTime.Unix() != epoch {
				t.Fatalf("%s mtime=%d, want %d", archiveName, header.ModTime.Unix(), epoch)
			}
			assertReleaseBinaryPlatform(t, archiveName, files[binary], platform)
			if platform == "linux_amd64" {
				switch binary {
				case "teamup":
					manager = files[binary]
				case "teamup-core":
					core = files[binary]
				}
			}
		}
		for _, spec := range releasePluginSpecs {
			archiveName := fmt.Sprintf("%s_%s_%s.tar.gz", spec.binary, version, platform)
			archiveData := requireReleaseAssetChecksum(t, first, archiveName)
			sidecarName := archiveName + ".sha256"
			sidecarData := requireReleaseAssetChecksum(t, first, sidecarName)
			assertPluginChecksumRecord(t, sidecarData, archiveName, archiveData)
			assertPluginReleaseArchive(t, readPluginReleaseArchive(t, archiveData), spec, version, platform, epoch)
		}
	}

	bin := t.TempDir()
	binaryPath := filepath.Join(bin, "teamup-core")
	if err := os.WriteFile(binaryPath, core, 0o755); err != nil {
		t.Fatal(err)
	}
	managerPath := filepath.Join(bin, "teamup")
	if err := os.WriteFile(managerPath, manager, 0o755); err != nil {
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
	managerVersion := exec.Command(managerPath, "version", "--json")
	managerVersion.Dir = bin
	managerOutput, err := managerVersion.Output()
	if err != nil {
		t.Fatalf("manager version dispatch: %v", err)
	}
	var managerInfo struct {
		Manager    releaseVersion `json:"manager"`
		CoreStatus string         `json:"core_status"`
	}
	if err := json.Unmarshal(managerOutput, &managerInfo); err != nil || managerInfo.Manager != want || managerInfo.CoreStatus != "no_project" {
		t.Fatalf("manager version = %#v, %v; want manager %#v without a project", managerInfo, err, want)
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

func TestR8LocalProjectInstallSelectsExecutable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping local project installer conformance")
	}
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceBinary := filepath.Join(root, "teamup-source")
	buildBinary(t, repository, sourceBinary, "./cmd/teamup-core")
	environment := releaseEnvironment(os.Environ(), "HOME="+filepath.Join(root, "home"))
	runReleaseCommand(t, sourceBinary, project, environment, "init", ".")
	if output, err := releaseCommand(sourceBinary, project, environment, "plugin", "list", "--json"); err == nil {
		t.Fatalf("unselected executable ran a project command: %s", output)
	}
	entry := filepath.Join(root, "teamup")
	buildBinary(t, repository, entry, "./cmd/teamup")
	runReleaseCommand(t, entry, project, environment, "install", sourceBinary)
	selected := filepath.Join(project, ".teamup", "programs", "core", "teamup-core")
	selectedBytes, err := os.ReadFile(selected)
	if err != nil {
		t.Fatal(err)
	}
	sourceBytes, err := os.ReadFile(sourceBinary)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(selectedBytes, sourceBytes) {
		t.Fatal("selected project executable differs from the installed source")
	}
	listed := runReleaseCommand(t, selected, project, environment, "plugin", "list", "--json")
	if !bytes.Contains(listed, []byte(`"plugins":[]`)) {
		t.Fatalf("selected project command did not list empty plugins: %s", listed)
	}
}
func buildReleaseFromExport(t *testing.T, repository, version, commit, epoch string) releaseAssets {
	t.Helper()
	root := t.TempDir()
	output := filepath.Join(root, "output")
	buildReleaseInto(t, repository, version, commit, epoch, output)

	checksum, err := os.ReadFile(filepath.Join(output, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	checksums := parseReleaseChecksums(t, checksum)
	entries, err := os.ReadDir(output)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			t.Fatalf("release output contains non-file %q", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(output, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = data
		if entry.Name() == "SHA256SUMS" {
			continue
		}
		expected, ok := checksums[entry.Name()]
		if (strings.HasSuffix(entry.Name(), ".tar.gz") || entry.Name() == "install.sh") && !ok {
			t.Fatalf("SHA256SUMS lacks release asset %s", entry.Name())
		}
		if ok {
			sum := sha256.Sum256(data)
			if expected != hex.EncodeToString(sum[:]) {
				t.Fatalf("SHA256SUMS entry for %s = %s, want %x", entry.Name(), expected, sum)
			}
		}
	}
	for name := range checksums {
		if files[name] == nil {
			t.Fatalf("SHA256SUMS names absent release asset %s", name)
		}
	}
	return releaseAssets{output: output, files: files, checksums: checksums}
}

func parseReleaseChecksums(t *testing.T, data []byte) map[string]string {
	t.Helper()
	checksums := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("checksum record = %q", line)
		}
		if _, exists := checksums[fields[1]]; exists {
			t.Fatalf("duplicate checksum record for %s", fields[1])
		}
		checksums[fields[1]] = fields[0]
	}
	return checksums
}

func requireReleaseAssetChecksum(t *testing.T, assets releaseAssets, name string) []byte {
	t.Helper()
	data, ok := assets.files[name]
	if !ok {
		t.Fatalf("release assets lack %s", name)
	}
	expected, ok := assets.checksums[name]
	if !ok {
		t.Fatalf("SHA256SUMS lacks %s", name)
	}
	sum := sha256.Sum256(data)
	if expected != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256SUMS entry for %s = %s, want %x", name, expected, sum)
	}
	return data
}

func releasePlatforms(t *testing.T, repository string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repository, "scripts", "platforms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			if seen[line] {
				t.Errorf("duplicate release platform %q", line)
				continue
			}
			seen[line] = true
			got = append(got, line)
		}
	}
	for _, required := range requiredReleasePlatforms {
		if !seen[required] {
			t.Errorf("release platforms %v lack required %s", got, required)
			got = append(got, required)
		}
	}
	return got
}

func assertReleaseAssetsEqual(t *testing.T, first, second releaseAssets) {
	t.Helper()
	if len(first.files) != len(second.files) {
		t.Fatalf("identical release inputs produced %d then %d assets", len(first.files), len(second.files))
	}
	for name, firstData := range first.files {
		secondData, ok := second.files[name]
		if !ok || !bytes.Equal(firstData, secondData) {
			t.Fatalf("identical release inputs produced different %s bytes", name)
		}
	}
}

func assertReleaseBinaryPlatform(t *testing.T, name string, data []byte, platform string) {
	t.Helper()
	switch platform {
	case "linux_amd64":
		binary, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s is not ELF: %v", name, err)
		}
		defer binary.Close()
		if binary.Class != elf.ELFCLASS64 || binary.Machine != elf.EM_X86_64 {
			t.Fatalf("%s is ELF class %s machine %s, want 64-bit amd64", name, binary.Class, binary.Machine)
		}
	case "darwin_arm64":
		binary, err := macho.NewFile(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s is not Mach-O: %v", name, err)
		}
		defer binary.Close()
		if binary.Magic != macho.Magic64 || binary.Cpu != macho.CpuArm64 {
			t.Fatalf("%s is Mach-O magic %#x cpu %s, want 64-bit arm64", name, binary.Magic, binary.Cpu)
		}
	default:
		t.Fatalf("no binary oracle for release platform %q", platform)
	}
}

func readReleaseArchive(t *testing.T, archivePath, checksum string) ([]byte, map[string][]byte, map[string]tar.Header) {
	t.Helper()
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if checksum != hex.EncodeToString(sum[:]) {
		t.Fatalf("checksum = %q, want %x", checksum, sum)
	}
	mutated := append([]byte(nil), data...)
	mutated[len(mutated)/2] ^= 1
	mutatedSum := sha256.Sum256(mutated)
	if checksum == hex.EncodeToString(mutatedSum[:]) {
		t.Fatal("checksum accepted a mutated archive")
	}
	gzipReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tarReader := tar.NewReader(gzipReader)
	files := map[string][]byte{}
	headers := map[string]tar.Header{}
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := files[header.Name]; exists {
			t.Fatalf("duplicate archive entry %q", header.Name)
		}
		files[header.Name], err = io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		headers[header.Name] = *header
	}
	if err := gzipReader.Close(); err != nil {
		t.Fatal(err)
	}
	return data, files, headers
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

	builder := exec.Command(filepath.Join(source, "scripts", "release-assets.sh"), version, commit, epoch, output)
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
