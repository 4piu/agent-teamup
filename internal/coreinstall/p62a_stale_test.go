package coreinstall

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// K-15 (contract 2026-10-30-p6-2a-codex-contract-claude.md §4, §5): a managed
// route is one whose arguments include `--managed`, or `hold --session-id`.
// The retired `--binding-id` / `--driver-socket` form is no longer a managed
// route, so an old process in that form is reported like any external one.
func TestP62aK15StaleConnectorsClassifiesTheFourArgumentManagedForm(t *testing.T) {
	root := t.TempDir()
	const boot = 2_000_000
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(fmt.Sprintf("cpu 1 2 3\nbtime %d\nprocesses 5\n", boot)), 0o644); err != nil {
		t.Fatal(err)
	}
	core := "/work/.teamup/programs/core/teamup-core"
	proc := func(pid int, args ...string) {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		stat := fmt.Sprintf("%d (teamup-core) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0 0\n", pid, int64(100*time.Second/time.Second*userHZ))
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	proc(201, core, "connector", "codex", "mcp", "--managed")                                                              // managed: skipped
	proc(202, core, "connector", "claude", "mcp", "--managed")                                                             // managed: skipped
	proc(203, core, "connector", "codex", "mcp", "--codex-bin", "codex", "--expected-room-id", "prj_x")                    // BYOC Codex: listed
	proc(204, core, "connector", "codex", "mcp", "--codex-bin", "codex", "--binding-id", "bnd_x", "--driver-socket", "/s") // retired form: listed
	proc(205, core, "connector", "codex", "hold", "--session-id", "123e4567-e89b-12d3-a456-426614174000")                  // managed hold: skipped
	upgrade := time.Unix(boot, 0).Add(1000 * time.Second)
	stale, err := staleExternalConnectors(root, core, upgrade)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, c := range stale {
		pids = append(pids, c.PID)
	}
	if fmt.Sprint(pids) != "[203 204]" {
		t.Fatalf("listed %v, want only the BYOC and retired-form processes [203 204]; --managed and hold --session-id are managed routes", pids)
	}
}
