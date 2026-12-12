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
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type pluginReleaseManifest struct {
	ManifestVersion int    `json:"manifest_version"`
	PluginID        string `json:"plugin_id"`
	ComponentKind   string `json:"component_kind"`
	PluginVersion   string `json:"plugin_version"`
	Protocol        struct {
		Min int `json:"min"`
		Max int `json:"max"`
	} `json:"protocol"`
	Entrypoint struct {
		Executable string   `json:"executable"`
		Arguments  []string `json:"arguments"`
	} `json:"entrypoint"`
}

type pluginReleaseEntry struct {
	header tar.Header
	data   []byte
}

type pluginReleaseSpec struct {
	name, binary, pluginID, kind string
	schemas                      []string // files under schemas/
	defaults                     []string // files under config-defaults/
}

var releasePluginSpecs = []pluginReleaseSpec{
	{name: "webui", binary: "teamup-webui", pluginID: "teamup.webui", kind: "client", schemas: []string{"plugin.schema.json"}, defaults: []string{"settings.json"}},
	{name: "session-manager", binary: "teamup-session-manager", pluginID: "teamup.session-manager", kind: "service", schemas: []string{"plugin.schema.json", "templates.schema.json"}, defaults: []string{"settings.json", "templates.json"}},
}

func TestPluginReleaseBuilderRejectsNonFileLicense(t *testing.T) {
	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	exportGitHead(t, repository, source)
	licensePath := filepath.Join(source, "LICENSE")
	if err := os.Remove(licensePath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(licensePath, 0o755); err != nil {
		t.Fatal(err)
	}
	currentBuilder, err := os.ReadFile(filepath.Join(repository, "scripts", "build-plugin-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "scripts", "build-plugin-release.sh"), currentBuilder, 0o755); err != nil {
		t.Fatal(err)
	}
	outputDirectory := filepath.Join(root, "output")
	builder := exec.Command(filepath.Join(source, "scripts", "build-plugin-release.sh"),
		"session-manager", "0.0.0-conformance", strings.Repeat("0", 40), "0", outputDirectory, "linux_amd64")
	builder.Dir = source
	output, err := builder.CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte("repository LICENSE must be a regular file when present")) {
		t.Fatalf("non-file license result: err=%v\n%s", err, output)
	}
	if _, err := os.Stat(outputDirectory); !os.IsNotExist(err) {
		t.Fatalf("invalid-license build created output directory: %v", err)
	}
}

func TestPluginReleasesAreReproducibleAndLocallyInstallable(t *testing.T) {
	if testing.Short() || os.Getenv("TEAMUP_RUN_PLUGIN_RELEASE_CONFORMANCE") != "1" {
		t.Skip("set TEAMUP_RUN_PLUGIN_RELEASE_CONFORMANCE=1 to build every optional plugin artifact")
	}

	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	commit := gitOutputAt(t, repository, "rev-parse", "HEAD")
	epochText := gitOutputAt(t, repository, "show", "-s", "--format=%ct", "HEAD")
	epoch, err := strconv.ParseInt(epochText, 10, 64)
	if err != nil {
		t.Fatalf("parse commit epoch %q: %v", epochText, err)
	}

	baseBinary := filepath.Join(t.TempDir(), "teamup")
	managerBinary := filepath.Join(t.TempDir(), "teamup-manager")
	baseBuild := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", baseBinary, "./cmd/teamup-core")
	baseBuild.Dir = repository
	baseBuild.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if output, err := baseBuild.CombinedOutput(); err != nil {
		t.Fatalf("build selection probe: %v\n%s", err, output)
	}
	buildBinary(t, repository, managerBinary, "./cmd/teamup")

	const version = "0.0.0-plugin-conformance"
	for _, spec := range releasePluginSpecs {
		t.Run(spec.name, func(t *testing.T) {
			for _, platform := range releasePlatforms(t, repository) {
				t.Run(platform, func(t *testing.T) {
					first := buildPluginReleaseFromExport(t, repository, spec.name, spec.binary, version, commit, epochText, platform, false)
					second := buildPluginReleaseFromExport(t, repository, spec.name, spec.binary, version, commit, epochText, platform, false)
					if !bytes.Equal(first.archive, second.archive) {
						t.Fatal("identical plugin release inputs produced different archive bytes")
					}
					bundle, entries := assertPluginReleaseArchive(t, first, spec, version, platform, epoch)

					if platform == "linux_amd64" {
						installReleasedPlugin(t, managerBinary, baseBinary, bundle, spec.binary, version, spec.schemas, spec.defaults, entries)
					}
				})
			}
		})
	}
	t.Run("session-manager-with-license", func(t *testing.T) {
		withLicense := buildPluginReleaseFromExport(t, repository, "session-manager", "teamup-session-manager", version, commit, epochText, "linux_amd64", true)
		bundle := fmt.Sprintf("teamup-session-manager_%s_linux_amd64", version)
		for _, entry := range withLicense.entries {
			if entry.header.Name == bundle+"/LICENSE" {
				if entry.header.Typeflag != tar.TypeReg || entry.header.Mode != 0o644 || len(entry.data) == 0 {
					t.Fatalf("included license metadata or content invalid: %#v", entry.header)
				}
				return
			}
		}
		t.Fatal("provided license missing from release archive")
	})
}

func assertPluginReleaseArchive(t *testing.T, release builtPluginRelease, spec pluginReleaseSpec, version, platform string, epoch int64) (string, map[string]pluginReleaseEntry) {
	t.Helper()
	bundle := fmt.Sprintf("%s_%s_%s", spec.binary, version, platform)
	executable := releaseExecutableName(spec.binary, platform)
	wantNames := []string{
		bundle + "/",
		bundle + "/THIRD_PARTY_NOTICES.txt",
		// Every plugin ships its defaults file and its settings schema.
		bundle + "/config-defaults/",
	}
	for _, name := range spec.defaults {
		wantNames = append(wantNames, bundle+"/config-defaults/"+name)
	}
	wantNames = append(wantNames, bundle+"/manifest.json", bundle+"/schemas/")
	for _, name := range spec.schemas {
		wantNames = append(wantNames, bundle+"/schemas/"+name)
	}
	wantNames = append(wantNames, bundle+"/"+executable)
	gotNames := make([]string, 0, len(release.entries))
	for _, entry := range release.entries {
		gotNames = append(gotNames, entry.header.Name)
		if entry.header.Uid != 0 || entry.header.Gid != 0 || entry.header.ModTime.Unix() != epoch {
			t.Fatalf("entry %q metadata uid=%d gid=%d mtime=%d", entry.header.Name, entry.header.Uid, entry.header.Gid, entry.header.ModTime.Unix())
		}
	}
	if strings.Join(gotNames, "\n") != strings.Join(wantNames, "\n") {
		t.Fatalf("archive entries = %q, want %q", gotNames, wantNames)
	}

	entries := make(map[string]pluginReleaseEntry, len(release.entries))
	for _, entry := range release.entries {
		entries[entry.header.Name] = entry
	}
	if entries[bundle+"/"].header.Typeflag != tar.TypeDir || entries[bundle+"/"].header.Mode != 0o755 {
		t.Fatalf("bundle directory metadata = %#v", entries[bundle+"/"].header)
	}
	for _, name := range []string{"THIRD_PARTY_NOTICES.txt", "manifest.json"} {
		entry := entries[bundle+"/"+name]
		if entry.header.Typeflag != tar.TypeReg || entry.header.Mode != 0o644 || len(entry.data) == 0 {
			t.Fatalf("data entry %s has type=%d mode=%#o bytes=%d", name, entry.header.Typeflag, entry.header.Mode, len(entry.data))
		}
	}
	binaryEntry := entries[bundle+"/"+executable]
	if binaryEntry.header.Typeflag != tar.TypeReg || binaryEntry.header.Mode != 0o755 || len(binaryEntry.data) == 0 {
		t.Fatalf("binary entry has type=%d mode=%#o bytes=%d", binaryEntry.header.Typeflag, binaryEntry.header.Mode, len(binaryEntry.data))
	}
	assertReleaseBinaryPlatform(t, bundle+"/"+executable, binaryEntry.data, platform)

	var manifest pluginReleaseManifest
	if err := json.Unmarshal(entries[bundle+"/manifest.json"].data, &manifest); err != nil {
		t.Fatalf("decode release manifest: %v", err)
	}
	if manifest.ManifestVersion != 2 || manifest.PluginID != spec.pluginID || manifest.ComponentKind != spec.kind ||
		manifest.PluginVersion != version || manifest.Protocol.Min != 2 || manifest.Protocol.Max != 2 ||
		manifest.Entrypoint.Executable != executable || manifest.Entrypoint.Arguments == nil {
		t.Fatalf("unexpected release manifest: %#v", manifest)
	}
	return bundle, entries
}

func installReleasedPlugin(t *testing.T, managerBinary, baseBinary, bundle, binary, version string, schemas, defaults []string, entries map[string]pluginReleaseEntry) {
	t.Helper()
	extractRoot := t.TempDir()
	bundleRoot := filepath.Join(extractRoot, bundle)
	if err := os.Mkdir(bundleRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	files := []string{"THIRD_PARTY_NOTICES.txt", "manifest.json", binary}
	for _, name := range defaults {
		files = append(files, "config-defaults/"+name)
	}
	for _, dir := range []string{"schemas", "config-defaults"} {
		if err := os.Mkdir(filepath.Join(bundleRoot, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range schemas {
		files = append(files, "schemas/"+name)
	}
	for _, name := range files {
		entry := entries[bundle+"/"+name]
		if err := os.WriteFile(filepath.Join(bundleRoot, name), entry.data, os.FileMode(entry.header.Mode)); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(extractRoot, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	environment := releaseEnvironment(os.Environ(), "HOME="+filepath.Join(extractRoot, "home"))
	runReleaseCommand(t, managerBinary, project, environment, "init", ".")
	runReleaseCommand(t, managerBinary, project, environment, "install", baseBinary)
	selected := filepath.Join(project, ".teamup", "programs", "core", "teamup-core")
	runReleaseCommand(t, managerBinary, project, environment, "install", bundleRoot)
	listed := exec.Command(selected, "plugin", "list", "--json")
	listed.Dir, listed.Env = project, environment
	output, err := listed.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte(`"observed_version":"`+version+`"`)) {
		t.Fatalf("list released plugin: %v\n%s", err, output)
	}
}

type builtPluginRelease struct {
	archive []byte
	entries []pluginReleaseEntry
}

func buildPluginReleaseFromExport(t *testing.T, repository, plugin, binary, version, commit, epoch, platform string, includeLicense bool) builtPluginRelease {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	exportGitHead(t, repository, source)
	currentBuilder, err := os.ReadFile(filepath.Join(repository, "scripts", "build-plugin-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "scripts", "build-plugin-release.sh"), currentBuilder, 0o755); err != nil {
		t.Fatal(err)
	}
	licensePath := filepath.Join(source, "LICENSE")
	if includeLicense {
		if err := os.WriteFile(licensePath, []byte("Teamup conformance fixture license; not for distribution.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	} else if err := os.Remove(licensePath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	outputDirectory := filepath.Join(root, "output")
	builder := exec.Command(filepath.Join(source, "scripts", "build-plugin-release.sh"), plugin, version, commit, epoch, outputDirectory, platform)
	builder.Dir = source
	builder.Env = releaseBuilderEnvironment(os.Environ(), os.Getenv("TEAMUP_RELEASE_STRICT_TOOLCHAIN") == "1")
	if output, err := builder.CombinedOutput(); err != nil {
		t.Fatalf("build %s plugin release: %v\n%s", plugin, err, output)
	}

	archiveName := fmt.Sprintf("%s_%s_%s.tar.gz", binary, version, platform)
	archivePath := filepath.Join(outputDirectory, archiveName)
	archiveData, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	checksumData, err := os.ReadFile(filepath.Join(outputDirectory, archiveName+".sha256"))
	if err != nil {
		t.Fatal(err)
	}
	assertPluginChecksumRecord(t, checksumData, archiveName, archiveData)
	return readPluginReleaseArchive(t, archiveData)
}

func assertPluginChecksumRecord(t *testing.T, checksumData []byte, archiveName string, archiveData []byte) {
	t.Helper()
	fields := strings.Fields(string(checksumData))
	sum := sha256.Sum256(archiveData)
	if len(fields) != 2 || fields[0] != hex.EncodeToString(sum[:]) || fields[1] != archiveName {
		t.Fatalf("invalid plugin checksum record %q", checksumData)
	}
	mutated := append([]byte(nil), archiveData...)
	mutated[len(mutated)/2] ^= 1
	mutatedSum := sha256.Sum256(mutated)
	if fields[0] == hex.EncodeToString(mutatedSum[:]) {
		t.Fatal("plugin checksum accepted a mutated archive")
	}
}

func readPluginReleaseArchive(t *testing.T, archiveData []byte) builtPluginRelease {
	t.Helper()
	gzipReader, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		t.Fatal(err)
	}
	defer gzipReader.Close()
	tarReader := tar.NewReader(gzipReader)
	var entries []pluginReleaseEntry
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, pluginReleaseEntry{header: *header, data: data})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].header.Name < entries[j].header.Name })
	return builtPluginRelease{archive: archiveData, entries: entries}
}

func exportGitHead(t *testing.T, repository, destination string) {
	t.Helper()
	archive := exec.Command("git", "-C", repository, "archive", "--format=tar", "HEAD")
	extractor := exec.Command("tar", "-xf", "-", "-C", destination)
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
}
