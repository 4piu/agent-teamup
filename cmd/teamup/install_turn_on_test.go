package main

import (
	"bytes"
	"errors"
	"path"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestInstallTurnOnRefusalReportsPendingAndExitsOne(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: root, Version: "1.0.0", Commit: "test", BuildTime: "test", ExecutableSHA256: digest},
	}); err != nil {
		t.Fatal(err)
	}
	const id = "fixture.service"
	if err := toolchain.UpdatePluginSelection(root, id, func(doc *toolchain.Document) error {
		doc.Plugins[id] = toolchain.Plugin{
			Source: "local", SourceRef: root, Version: "1.0.0", Revision: 1,
			Manifest:       path.Join(".teamup", "programs", "plugins", id, "1.0.0", digest, "manifest.json"),
			ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest,
		}
		doc.PluginRevisions[id] = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	args := []string{"install", "test-bundle"}
	results := []plugininstall.Result{{PluginID: id}}
	for _, test := range []struct {
		name   string
		fault  error
		stderr string
	}{
		{
			name: "enable refused", fault: errors.New("operation is not authorized"),
			stderr: "fixture.service is installed but couldn't be turned on: operation is not authorized. It turns on the next time Teamup reaches the room.\n",
		},
		{
			name: "removal failed", fault: &toolchain.PendingTurnOnFileError{Err: errors.New("write failed")},
			stderr: "Couldn't update .teamup/run/pending-turn-on.json: write failed\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := installTurnOnFailure(root, results, test.fault)
			var stderr bytes.Buffer
			if code := reportCommandResult(args, err, &stderr); code != 1 || stderr.String() != test.stderr {
				t.Fatalf("install exit = %d, stderr = %q", code, &stderr)
			}
			pending, err := toolchain.PendingTurnOns(root)
			if _, exists := pending[id]; err != nil || !exists {
				t.Fatalf("pending turn-on lost after failure: %v, %v", pending, err)
			}
		})
	}
}
