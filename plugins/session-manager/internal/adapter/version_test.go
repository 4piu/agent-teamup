package adapter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadAppVersion(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
	}{
		{"first trimmed line", `printf '  App Version 1.2.3  \nignored\n'`, "App Version 1.2.3"},
		{"empty first line", `printf ' \nignored\n'`, ""},
		{"nonzero exit", `printf '1.2.3\n'; exit 7`, ""},
		{"byte bound", "printf '%s' '" + strings.Repeat("a", 127) + "éextra'", strings.Repeat("a", 127)},
		{"deadline", "while true; do :; done", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := t.TempDir()
			binary := filepath.Join(project, "fake-app")
			script := "#!/bin/sh\n[ \"$1\" = '--version' ] && [ \"$PWD\" = \"" + project + "\" ] || exit 3\n" + tc.output + "\n"
			if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tc.name == "deadline" {
				bounded, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				ctx = bounded
			}
			if got := ReadAppVersion(ctx, binary, project); got != tc.want {
				t.Fatalf("version=%q, want %q", got, tc.want)
			}
		})
	}
}
