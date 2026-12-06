package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestCLIFIX2MenuListsOnlyAgents(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		members string
		count   string
	}{
		{`{"id":"mem_owner","kind":"human","membership":"active"}`, "0"},
		{`{"kind":"human"},{"id":"mem_a","kind":"agent","display_name":"A"},{"id":"mem_b","kind":"agent","display_name":"B","membership":"active"}`, "2"},
		{`{"kind":"human"},{"id":"mem_a","kind":"agent","display_name":"A"},{"id":"mem_b","kind":"agent","display_name":"B","membership":"dismissed"}`, "1"},
	} {
		exe := testCommand(t, commandFixture{Default: `{"members":[` + tc.members + `]}`, Hosts: `{"hosts":[]}`})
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
		exe := testCommand(t, commandFixture{Default: fmt.Sprintf(`{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed","worker":%s}]}`, worker), Hosts: `{"hosts":` + hosts + `}`, History: `{"items":` + history + `}`})
		m := newTUIModel(exe)
		m.cwd = root
		actions := m.workerActions()
		if len(actions) != 1 || actions[0].Detail != stage.want {
			t.Fatalf("stage %s actions=%+v", stage.state, actions)
		}
	}
}
