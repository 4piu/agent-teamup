package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestCLIFIX2HeaderCountsOnlyListedAgents(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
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
		status := inspectTUIStatus(root, exe)
		if status.Workers != tc.count {
			t.Errorf("members=%s Workers=%s want %s", tc.members, status.Workers, tc.count)
		}
		m := newTUIModel(exe)
		m.cwd = root
		m.status = status
		if !strings.Contains(m.View(), "Workers: "+tc.count+"\n") {
			t.Errorf("header=%q", m.View())
		}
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
		{"creating", "", "Creating…"}, {"unreported", "", "Not reported yet"}, {"starting", "busy", "Starting"}, {"running", "idle", "Idle"}, {"running", "busy", "Working"}, {"offline", "busy", "Host offline"},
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
