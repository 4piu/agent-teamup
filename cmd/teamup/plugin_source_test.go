package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPluginSourceVersionUpload(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core:    toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: digest},
		Plugins: map[string]toolchain.Plugin{"fixture.upload": {Source: "upload", SourceRef: "my-plugin.tgz", Version: "1.0", Revision: 1, Manifest: ".teamup/programs/plugins/fixture.upload/1/manifest.json", ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest, ArchiveSHA256: digest}}, PluginRevisions: map[string]int64{"fixture.upload": 1}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	doc, err := toolchain.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writeOrigins(&out, doc)
	if !strings.Contains(out.String(), "from my-plugin.tgz (upload, origin unknown)") {
		t.Fatal(out.String())
	}
}
