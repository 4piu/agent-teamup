package packageacquire

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZIPBundleMatchesTarBundle(t *testing.T) {
	const folder = "plugin_1.0"
	files := map[string]string{
		folder + "/manifest.json":           `{"manifest_version":2,"plugin_id":"fixture.archive","component_kind":"client","display_name":"Archive Fixture","plugin_version":"1.0.0","protocol":{"min":2,"max":2},"entrypoint":{"executable":"entrypoint","arguments":[]},"managed_adapters":[],"operations":[]}`,
		folder + "/entrypoint":              "#!/bin/sh\nexit 0\n",
		folder + "/THIRD_PARTY_NOTICES.txt": "none\n",
	}
	tarPath := archiveFixture(t, files)
	zipPath := zipFixture(t, "plugin.zip", func(writer *zip.Writer) {
		addZIPFixtureEntry(t, writer, folder+"/", os.ModeDir|0o755, zip.Store, "")
		addZIPFixtureEntry(t, writer, folder+"/manifest.json", 0o755, zip.Store, files[folder+"/manifest.json"])
		addZIPFixtureEntry(t, writer, folder+"/THIRD_PARTY_NOTICES.txt", 0o755, zip.Store, files[folder+"/THIRD_PARTY_NOTICES.txt"])
		addZIPFixtureEntry(t, writer, folder+"/entrypoint", 0o641, zip.Deflate, files[folder+"/entrypoint"])
	})
	unpack := func(archive string) string {
		t.Helper()
		kind, artifact, digest, cleanup, err := Unpack(archive, t.TempDir())
		t.Cleanup(cleanup)
		if err != nil || kind != "plugin" || filepath.Base(artifact) != folder {
			t.Fatalf("unpack %s: kind=%q artifact=%q error=%v", archive, kind, artifact, err)
		}
		data, err := os.ReadFile(archive)
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("%x", sha256.Sum256(data)); digest != want {
			t.Fatalf("digest = %s, want %s", digest, want)
		}
		return artifact
	}
	tarBundle, zipBundle := unpack(tarPath), unpack(zipPath)
	for name, want := range files {
		for _, bundle := range []string{tarBundle, zipBundle} {
			file := filepath.Join(bundle, filepath.Base(name))
			data, err := os.ReadFile(file)
			if err != nil || string(data) != want {
				t.Fatalf("%s = %q, %v, want %q", file, data, err, want)
			}
			if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o700 {
				t.Fatalf("%s: unexpected executable mode (%v, %v)", file, info, err)
			}
		}
	}
}

func TestZIPArchiveRefusesInvalidEntries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entry    string
		mode     os.FileMode
		unixMode uint32
		flags    uint16
		method   uint16
		repeat   int
		want     string
	}{
		{name: "parent", entry: "../outside", want: "unsafe"},
		{name: "absolute", entry: "/packageacquire-test", want: "unsafe"},
		{name: "backslash", entry: `plugin\entry`, want: "unsafe"},
		{name: "NUL", entry: "plugin/entry\x00", want: "unsafe"},
		{name: "duplicate", entry: "plugin/entry", repeat: 2, want: "duplicate"},
		{name: "symlink", entry: "plugin/entry", mode: os.ModeSymlink, want: "entry type"},
		{name: "special mode", entry: "plugin/entry", mode: os.ModeNamedPipe, want: "entry type"},
		{name: "unknown Unix type", entry: "plugin/entry", unixMode: 0o160000 | 0o600, want: "entry type"},
		{name: "too many entries", entry: "plugin/entry", repeat: 256, want: "too many"},
		{name: "encrypted", entry: "plugin/entry", flags: 1, want: "encrypted"},
		{name: "compression", entry: "plugin/entry", method: 12, want: "compression"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scratch := t.TempDir()
			entry := tc.entry
			if tc.name == "absolute" {
				entry = filepath.Join(scratch, "outside")
			}
			archive := zipFixture(t, "plugin.zip", func(writer *zip.Writer) {
				addZIPFixtureEntry(t, writer, "plugin/manifest.json", 0o600, zip.Store, "{}")
				for i := 0; i < max(1, tc.repeat); i++ {
					name := entry
					if tc.name == "too many entries" {
						name = fmt.Sprintf("%s-%d", entry, i)
					}
					h := &zip.FileHeader{Name: name, Flags: tc.flags, Method: tc.method}
					if tc.unixMode != 0 {
						// SetMode encodes known types only. Set the raw Unix mode for this fixture.
						h.CreatorVersion = 3 << 8
						h.ExternalAttrs = tc.unixMode << 16
					} else {
						h.SetMode(tc.mode | 0o600)
					}
					if _, err := writer.CreateRaw(h); err != nil {
						t.Fatal(err)
					}
				}
			})
			assertZIPRefused(t, archive, scratch, tc.want)
		})
	}
}

func TestZIPArchiveRefusesOversizedOutput(t *testing.T) {
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	checksum := crc32.NewIEEE()
	chunk := make([]byte, 1<<20)
	for written := 0; written < maxUnpackedBytes; written += len(chunk) {
		if _, err := writer.Write(chunk); err != nil {
			t.Fatal(err)
		}
		_, _ = checksum.Write(chunk)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		declared uint64
		want     string
	}{
		{name: "actual output exceeds remaining budget", declared: maxUnpackedBytes, want: "unpacked size limit"},
		{name: "underdeclared size", declared: 1, want: zip.ErrFormat.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archive := zipFixture(t, "plugin.zip", func(writer *zip.Writer) {
				addZIPFixtureEntry(t, writer, "plugin/manifest.json", 0o600, zip.Store, "{}")
				entry, err := writer.CreateRaw(&zip.FileHeader{
					Name: "plugin/data", Method: zip.Deflate, CRC32: checksum.Sum32(),
					CompressedSize64: uint64(compressed.Len()), UncompressedSize64: tc.declared,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := entry.Write(compressed.Bytes()); err != nil {
					t.Fatal(err)
				}
			})
			assertZIPRefused(t, archive, t.TempDir(), tc.want)
		})
	}
}

func TestPackageArchiveFormatUsesContent(t *testing.T) {
	tarPath := archiveFixture(t, map[string]string{"plugin/manifest.json": "{}"})
	tarAsZIP := filepath.Join(t.TempDir(), "x.zip")
	if err := os.Rename(tarPath, tarAsZIP); err != nil {
		t.Fatal(err)
	}
	zipAsTar := zipFixture(t, "x.tar.gz", func(writer *zip.Writer) {
		addZIPFixtureEntry(t, writer, "plugin/manifest.json", 0o600, zip.Deflate, "{}")
	})
	for _, archive := range []string{tarAsZIP, zipAsTar} {
		t.Run(filepath.Base(archive), func(t *testing.T) {
			kind, _, _, cleanup, err := Unpack(archive, t.TempDir())
			defer cleanup()
			if err != nil || kind != "plugin" {
				t.Fatalf("kind=%q, error=%v", kind, err)
			}
		})
	}
	t.Run("text", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "x.zip")
		if err := os.WriteFile(file, []byte("plain text file"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, _, cleanup, err := Unpack(file, t.TempDir())
		defer cleanup()
		if err == nil {
			t.Fatal("accepted text as an archive")
		}
	})
}

func assertZIPRefused(t *testing.T, archive, scratch, want string) {
	t.Helper()
	stage := filepath.Join(scratch, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	_, _, _, cleanup, err := Unpack(archive, stage)
	cleanup()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Unpack error = %v, want %q", err, want)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 1 || entries[0].Name() != "stage" {
		t.Fatalf("files left outside staging root: %v, %v", entries, err)
	}
	entries, err = os.ReadDir(stage)
	if err != nil || len(entries) != 0 {
		t.Fatalf("files left in staging root: %v, %v", entries, err)
	}
}

func zipFixture(t *testing.T, name string, write func(*zip.Writer)) string {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	write(writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func addZIPFixtureEntry(t *testing.T, writer *zip.Writer, name string, mode os.FileMode, method uint16, contents string) {
	t.Helper()
	header := &zip.FileHeader{Name: name, Method: method}
	header.SetMode(mode)
	entry, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if contents != "" {
		if _, err := entry.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
}
