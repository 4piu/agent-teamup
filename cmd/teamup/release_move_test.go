package main

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestProjectMoveCandidates(t *testing.T) {
	for _, excluded := range []string{"stop", "status", "check", "config", "backup"} {
		if moveBeforeCommand(excluded) {
			t.Errorf("%s would move the project", excluded)
		}
	}
	if !moveBeforeCommand("start") || !moveBeforeCommand("members") {
		t.Fatal("room commands should move a stopped project")
	}
	doc := toolchain.Document{
		Core: toolchain.Core{Version: "0.2.2", Source: "release"},
		Plugins: map[string]toolchain.Plugin{
			"teamup.session-manager": {Version: "dev", Source: "dir"},
			"teamup.webui":           {Version: "0.2.1", Source: "release"},
			"other.plugin":           {Version: "0.2.2", Source: "local"},
		},
	}
	parts := projectMoveParts(doc, "0.2.3")
	if len(parts) != 2 || parts[0].label != "core" || parts[1].label != "teamup.webui" {
		t.Fatalf("move parts: %+v", parts)
	}
	if parts := projectMoveParts(doc, "dev"); len(parts) != 0 {
		t.Fatalf("source launcher move parts: %+v", parts)
	}
	doc.Core.Source = "dir"
	if parts := projectMoveParts(doc, "0.2.3"); len(parts) != 0 {
		t.Fatalf("source core move parts: %+v", parts)
	}
}

func TestMoveStagingChecksCoreEntryProtocolInBothDirections(t *testing.T) {
	oldMinimum := management.MinEntryProtocol
	t.Cleanup(func() { management.MinEntryProtocol = oldMinimum })
	const release = "1.2.0"
	identity := buildinfo.Current()
	identity.Version = release
	versionJSON, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		minimum int
		peerMin int
		want    string
	}{
		{name: "compatible", minimum: 1, peerMin: 1},
		{name: "core requires newer launcher", minimum: 1, peerMin: management.EntryProtocol + 1, want: "needs a newer teamup command"},
		{name: "launcher requires newer core", minimum: management.EntryProtocol + 1, peerMin: 1, want: "older than this teamup command supports"},
	} {
		t.Run(test.name, func(t *testing.T) {
			management.MinEntryProtocol = strconv.Itoa(test.minimum)
			info := management.CurrentCore(2)
			info.Version = release
			info.MinEntryProtocol = test.peerMin
			metadata, err := json.Marshal(info)
			if err != nil {
				t.Fatal(err)
			}
			core := filepath.Join(t.TempDir(), programName("teamup-core"))
			copyTestCommand(t, core, commandFixture{Default: string(metadata), Cases: []commandFixtureCase{
				{Contains: "version --json", Output: string(versionJSON)},
			}})
			artifact := installArtifact{kind: "core", path: core, version: release}
			protocol, err := checkMoveArtifact("", artifact, 0, toolchain.Document{})
			if test.want == "" {
				if err != nil || protocol != info.PluginProtocol {
					t.Fatalf("staging protocol = %d, error = %v", protocol, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("staging error = %v, want %q", err, test.want)
			}
		})
	}
}
