package toolchain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestExactCorePinAndStrictUpdate(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(root, ".teamup", "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(binDir, ProgramName("teamup"))
	writeVersionFixture(t, binary)
	fixture, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := SHA256File(binary)
	if err != nil {
		t.Fatal(err)
	}
	doc := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "1.2.3", Commit: "abc", BuildTime: "now", ExecutableSHA256: digest}}
	if err := Create(root, doc); err != nil {
		t.Fatal(err)
	}
	if err := VerifyCore(root, binary); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := Update(root, func(*Document) error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("read-only update rewrote toolchain")
	}
	if err := os.WriteFile(binary, append(fixture, []byte("# changed\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := VerifyCore(root, binary); err != nil {
		t.Fatalf("same build with changed bytes: %v", err)
	}
	if err := Update(root, func(doc *Document) error { doc.Core.BuildTime = "different"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := VerifyCore(root, binary); err == nil || !strings.Contains(err.Error(), "build identity") {
		t.Fatalf("wrong build: %v", err)
	}
}

func TestV2DirectoryProvenanceRoundTrip(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	commit, dirty := strings.Repeat("a", 40), true
	doc := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{
		Source: "dir", SourceRef: filepath.Join(root, "checkout"), Origin: Origin{Kind: "dir", Path: filepath.Join(root, "checkout"), Commit: &commit, Dirty: &dirty},
		Version: "dev", Commit: "unknown", BuildTime: "unknown", ExecutableSHA256: strings.Repeat("b", 64),
	}}
	if err := Create(root, doc); err != nil {
		t.Fatal(err)
	}
	got, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Core.Origin.Kind != "dir" || got.Core.Origin.Path != filepath.Join(root, "checkout") || got.Core.Origin.Commit == nil || *got.Core.Origin.Commit != commit || got.Core.Origin.Dirty == nil || !*got.Core.Origin.Dirty {
		t.Fatalf("origin = %#v", got.Core.Origin)
	}
}

func TestReadRejectsUnknownDuplicateAndUnsafeSelection(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	base := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "dev", Commit: "abc", BuildTime: "now", ExecutableSHA256: strings.Repeat("a", 64)}}
	data, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(string(data), `"platform":"`+Platform+`"`, `"platform":"`+Platform+`","platform":"`+Platform+`"`, 1),
		strings.Replace(string(data), `"platform":"`+Platform+`"`, `"platform":"`+Platform+`","unknown":1`, 1),
		strings.Replace(string(data), `"platform":"`+Platform+`"`, `"platform":"other"`, 1),
	} {
		if err := os.WriteFile(Path(root), []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(root); err == nil {
			t.Fatalf("accepted invalid toolchain %s", invalid)
		}
	}
	base.Plugins = map[string]Plugin{}
	base.PluginRevisions = map[string]int64{"example.plugin": 1}
	base.Plugins["example.plugin"] = Plugin{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "1.0", Revision: 1, Manifest: ".teamup/programs/plugins/../../escape/manifest.json", ManifestSHA256: strings.Repeat("b", 64), ExecutableSHA256: strings.Repeat("c", 64)}
	if err := base.Validate(); err == nil {
		t.Fatal("accepted traversal manifest path")
	}
	base.Plugins["example.plugin"] = Plugin{Source: "external", Version: "1.0", Revision: 1,
		Manifest: "/tmp/plugin/manifest.json", ManifestSHA256: strings.Repeat("b", 64)}
	if err := base.Validate(); err == nil {
		t.Fatal("accepted removed external plugin selection")
	}
}

// every origin kind records the path its table names, so a
// record of any kind is valid and `teamup version` can always show a path.
func TestSourcePathRulesPerKind(t *testing.T) {
	root := t.TempDir()
	digest := strings.Repeat("a", 64)
	for _, test := range []struct {
		kind, path string
		valid      bool
	}{
		{"dir", filepath.Join(root, "teamup"), true},
		{"file", filepath.Join(root, "teamup-core"), true},
		{"local", filepath.Join(root, "example"), true},
		{"local", "relative/bundle", false},
		{"local", "", false},
		{"dir", "/a/../b", false},
		{"file", "/a/b/", false},
		{"dir", "relative", false},
		{"release", "webui@1.2.3", true},
		{"release", "core@1.2.0", true},
		{"release", "teamup.webui@0.4.1", true},
		{"release", "!!!@1.2.0", false},
		{"release", ".@1.2.0", false},
		{"release", "Core@1.2.0", false},
		{"release", "a..b@1.2.0", false},
		{"release", strings.Repeat("a", 129) + "@1.2.0", false},
		{"release", "core@", false},
		{"release", "@1.0", false},
		{"release", "core@1 2", false},
		{"release", "core@a/b", false},
		{"release", "core@1@2", false},
		{"release", "core", false},
		{"release", "", false},
		{"url", "https://example.com/teamup.tar.gz", true},
		{"url", "http://example.com/teamup.tar.gz", false},
	} {
		doc := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{Source: test.kind, SourceRef: test.path, Version: "1", Commit: "abc", BuildTime: "now", ExecutableSHA256: digest}}
		if test.kind == "release" || test.kind == "url" {
			doc.Core.ArchiveSHA256 = digest
		}
		if err := doc.Validate(); (err == nil) != test.valid {
			t.Errorf("%s %q: valid=%v, err=%v", test.kind, test.path, test.valid, err)
		}
	}
}

func TestChannelRecordAndRefusal(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	doc := Document{FormatVersion: FormatVersion, Platform: Platform, Core: Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "1", Commit: "a", BuildTime: "n", ExecutableSHA256: strings.Repeat("0", 64)}}
	if err := Create(root, doc); err != nil {
		t.Fatal(err)
	}
	read, err := Read(root)
	if err != nil || read.Channel != "" || read.ReleaseChannel() != ChannelStable {
		t.Fatalf("absent channel is stable: %+v %v", read, err)
	}
	if err := Update(root, func(d *Document) error { d.Channel = ChannelDev; return nil }); err != nil {
		t.Fatal(err)
	}
	if read, err = Read(root); err != nil || read.ReleaseChannel() != ChannelDev {
		t.Fatalf("recorded channel: %+v %v", read, err)
	}
	data, err := os.ReadFile(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	const retiredChannel = "night" + "ly"
	for _, channel := range []string{"beta", retiredChannel, ""} {
		bad := strings.Replace(string(data), `"channel": "dev"`, `"channel": "`+channel+`"`, 1)
		if bad == string(data) {
			t.Fatalf("channel not in document: %s", data)
		}
		if err := os.WriteFile(Path(root), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(root); err == nil || err.Error() != "unsupported channel "+channel {
			t.Fatalf("unsupported channel %q: %v", channel, err)
		}
	}
}
