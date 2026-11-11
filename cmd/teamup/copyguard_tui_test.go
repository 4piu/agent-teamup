package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestReviewerCopyguardTUIShowsRootRefusal(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "moved"}[moved], func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			selected, err := runtimecore.Init(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			paths, err := localruntime.ResolvePaths(root, selected.Binding.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			descriptor, err := localruntime.NewDescriptor(t.TempDir(), paths.ProjectID, paths.SocketPath, localruntime.StateReady)
			if err != nil {
				t.Fatal(err)
			}
			if moved {
				descriptor.ProjectRootDevice, descriptor.ProjectRootInode, err = localruntime.RootFileIdentity(root)
				if err != nil {
					t.Fatal(err)
				}
			}
			raw, err := json.Marshal(descriptor)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths.DescriptorPath, raw, 0600); err != nil {
				t.Fatal(err)
			}
			_, refusal := runtimecore.Probe(ctx, root)
			if !localruntime.IsRootRefusal(refusal) {
				t.Fatalf("fixture did not produce root refusal: %v", refusal)
			}
			core := corePath(root)
			if err := os.MkdirAll(filepath.Dir(core), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(core, []byte("#!/bin/sh\necho '{\"name\":\"teamup\",\"version\":\"1.2.3\",\"commit\":\"abc\",\"build_time\":\"now\"}'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			digest, err := toolchain.SHA256File(core)
			if err != nil {
				t.Fatal(err)
			}
			if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: "/fixture", Version: "1.2.3", Commit: "abc", BuildTime: "now", ExecutableSHA256: digest}}); err != nil {
				t.Fatal(err)
			}
			t.Chdir(root)
			// The launcher must fail before it opens a terminal, preserving the type
			// and exact recovery text rather than only rendering a warning.
			if err := runTUI(); !localruntime.IsRootRefusal(err) || err.Error() != refusal.Error() {
				t.Fatalf("launcher initialization = %v, want typed %q", err, refusal)
			}
			model := newTUIModel(core)
			if view := model.View(); !strings.Contains(view, refusal.Error()) {
				t.Fatalf("launcher hid root refusal %q; view:\n%s", refusal, view)
			}
		})
	}
}
