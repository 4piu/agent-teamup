package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

func TestLocalOpenCodePreparePinsVersionModelAndInstalledPlugin(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	executable := executableFixture(t, bin, "opencode")
	teamupExecutable := executableFixture(t, bin, "teamup")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf 'opencode v2.0.10\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(root, ".opencode", "plugins", "teamup.js")
	if err := os.MkdirAll(filepath.Dir(plugin), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := NewLocalOpenCodeRuntime(nil)
	profile := config.Profile{
		Adapter: config.OpenCodeAdapterID, SupportedVersion: config.OpenCodePinnedVersion,
		Workspace: root, OpenCodeBinary: executable, TeamupBinary: teamupExecutable, Model: "provider/model", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	prepared, err := runtime.PrepareContext(context.Background(), profile)
	if err != nil || prepared.OpenCodeBinary != executable || prepared.SupportedVersion != "2.0.10" {
		t.Fatalf("prepared=%#v err=%v", prepared, err)
	}
	model, err := openCodeModel(prepared)
	if err != nil || model.ProviderID != "provider" || model.ID != "model" || model.Variant != "low" {
		t.Fatalf("model=%#v err=%v", model, err)
	}
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("managed prepare did not install the owned plugin: %v", err)
	}
	if err := os.Remove(plugin); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.PrepareContext(context.Background(), profile); err != nil {
		t.Fatalf("missing Teamup plugin was not prepared: %v", err)
	}
	if err := os.WriteFile(plugin, []byte("user plugin"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.PrepareContext(context.Background(), profile); err == nil {
		t.Fatal("unrelated plugin was overwritten")
	}
}

func TestOpenCodeModelSupportsNestedNativeIDsAndRejectsInvalidReferences(t *testing.T) {
	nested, err := openCodeModel(config.Profile{Model: "provider/owner/model", ReasoningEffort: ""})
	if err != nil || nested.ProviderID != "provider" || nested.ID != "owner/model" || nested.Variant != "" {
		t.Fatalf("nested=%#v err=%v", nested, err)
	}
	for _, model := range []string{"model", "/model", "provider/", "provider/mo del", "provider/model#variant"} {
		profile := config.Profile{Model: model, ReasoningEffort: "low"}
		if _, err := openCodeModel(profile); err == nil {
			t.Fatalf("invalid model accepted: %q", model)
		}
	}
}
