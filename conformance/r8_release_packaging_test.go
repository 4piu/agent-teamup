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
}

func buildReleaseFromExport(t *testing.T, repository, version, commit, epoch string) releaseArchive {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	output := filepath.Join(root, "output")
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
	builder.Env = append(os.Environ(), "TEAMUP_RELEASE_ALLOW_TOOLCHAIN_MISMATCH=1")
	if output, err := builder.CombinedOutput(); err != nil {
		t.Fatalf("build release: %v\n%s", err, output)
	}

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
