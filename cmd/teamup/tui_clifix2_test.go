package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIFIX2MenuListsOnlyAgents(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "query")
	for _, tc := range []struct {
		members string
		count   string
	}{
		{`{"id":"mem_owner","kind":"human","membership":"active"}`, "0"},
		{`{"kind":"human"},{"id":"mem_a","kind":"agent","display_name":"A"},{"id":"mem_b","kind":"agent","display_name":"B","membership":"active"}`, "2"},
		{`{"kind":"human"},{"id":"mem_a","kind":"agent","display_name":"A"},{"id":"mem_b","kind":"agent","display_name":"B","membership":"dismissed"}`, "1"},
	} {
		script := fmt.Sprintf("#!/bin/sh\ncase \"$2\" in hosts) echo '{\"hosts\":[]}' ;; *) echo '{\"members\":[%s]}' ;; esac\n", tc.members)
		if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		m := newTUIModel(exe)
		m.cwd = root
		actions := m.workerActions()
		count := 0
		for _, a := range actions {
			if strings.HasPrefix(a.ID, "worker-member:") {
				count++
			}
		}
		if fmt.Sprint(count) != tc.count {
			t.Errorf("manage list count=%d want %s", count, tc.count)
		}
	}
}

func TestCLIFIX2TUIBadgeSequence(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "query")
	worker := `null`
	history := `[{"kind":"create","state":"pending"}]`
	hosts := `[{"host_id":"svc_h"}]`
	for _, stage := range []struct{ state, sub, want string }{
		{"creating", "", "Creating…"}, {"unreported", "", "Not reported yet"}, {"starting", "busy", "Starting"}, {"running", "idle", "Idle"}, {"running", "busy", "Working"}, {"offline", "busy", "Agent manager offline"},
	} {
		switch stage.state {
		case "creating":
		case "unreported":
			history = `[]`
		case "offline":
			hosts = `[]`
		default:
			worker = fmt.Sprintf(`{"state":%q,"sub_state":%q,"host_id":"svc_h"}`, stage.state, stage.sub)
		}
		script := fmt.Sprintf("#!/bin/sh\ncase \"$2\" in hosts) echo '{\"hosts\":%s}' ;; history) echo '{\"items\":%s}' ;; *) echo '{\"members\":[{\"id\":\"mem_w\",\"kind\":\"agent\",\"display_name\":\"Dev\",\"control_mode\":\"managed\",\"worker\":%s}]}' ;; esac\n", hosts, history, worker)
		if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		m := newTUIModel(exe)
		m.cwd = root
		actions := m.workerActions()
		if len(actions) != 1 || actions[0].Detail != stage.want {
			t.Fatalf("stage %s actions=%+v", stage.state, actions)
		}
	}
}
