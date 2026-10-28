//go:build linux

package runtime

import (
	"context"
	"testing"
)

func TestResolveLifecycleWarnClassDoesNotSetLifecycleError(t *testing.T) {
	for _, tc := range []struct{ name, file, text string }{
		{"retired key", "settings.json", `{"format_version":2,"agents_after_server_restart":"off","excerpt_bytes":300}`},
		{"templates", "templates.json", `{"broken":`},
		{"member", "members/mem_00000000000000000000000000.json", `{"broken":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if _, err := Init(context.Background(), root); err != nil {
				t.Fatal(err)
			}
			resolved, err := resolveLifecycle(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			writeConfigFile(t, resolved.paths.ConfigDir, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
			writeConfigFile(t, resolved.paths.ConfigDir, tc.file, tc.text)
			resolved, err = resolveLifecycle(context.Background(), root)
			if err != nil || resolved.lifecycleError != nil || !resolved.onDemandKnown {
				t.Fatalf("warning blocked parent start: %v / %v", err, resolved.lifecycleError)
			}
			if resolved.config.Settings.ExcerptBytes != 300 {
				t.Fatal("parent discarded valid settings")
			}
			writeConfigFile(t, resolved.paths.ConfigDir, "settings.json", `{"format_version":`)
			resolved, err = resolveLifecycle(context.Background(), root)
			if err != nil || resolved.lifecycleError == nil {
				t.Fatalf("whole settings parse failure not refused: %v", err)
			}
		})
	}
}
