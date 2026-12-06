package cli

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedConnectorProjectRefusals(t *testing.T) {
	for _, app := range []string{"claude", "codex", "opencode", "copilot", "antigravity"} {
		for _, tail := range [][]string{nil, {"--project", "relative"}, {"--project", t.TempDir()}} {
			t.Run(app+strings.Join(tail, "/"), func(t *testing.T) {
				args := append([]string{app, "mcp", "--managed"}, tail...)
				var out, stderr bytes.Buffer
				code := runConnector(args, strings.NewReader(""), &out, &stderr)
				want := "Managed connectors need --project <absolute project root>."
				if len(tail) == 2 && filepath.IsAbs(tail[1]) {
					want = fmt.Sprintf("no binding found from %q", tail[1])
				}
				if code != ExitUnavailable || !strings.Contains(stderr.String(), want) || out.Len() != 0 {
					t.Fatalf("code=%d stdout=%q stderr=%q; want exit4 containing %q", code, out.String(), stderr.String(), want)
				}
			})
		}
	}
}
