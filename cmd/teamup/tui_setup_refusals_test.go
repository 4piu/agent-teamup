package main

import (
	"testing"
)

func TestMenuWorkerBadgesAndStoppedGuidance(t *testing.T) {
	for _, tc := range []struct{ name, member, history, want string }{
		{"busy BYOC", `{"id":"mem_w","kind":"agent","display_name":"Dev","presence":"online","activity":{"status":"busy"}}`, `[]`, "Working"},
		{"idle BYOC", `{"id":"mem_w","kind":"agent","display_name":"Dev","presence":"online","activity":{"status":"idle"},"mail_paused":true}`, `[]`, "Idle · messages paused"},
		{"unreported", `{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed"}`, `[]`, "Not reported yet"},
		{"creating", `{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed"}`, `[{"kind":"create","state":"pending"}]`, "Creating…"},
		{"empty", "", `[]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := testCommand(t, commandFixture{Default: `{"members":[` + tc.member + `]}`, Hosts: `{"hosts":[]}`, History: `{"items":` + tc.history + `}`})
			m := newTUIModel(exe)
			m.cwd = dir
			actions := m.workerActions()
			if tc.name == "empty" {
				if len(actions) != 0 {
					t.Fatalf("expected an empty catalog, got %v", actions)
				}
				return
			}
			if len(actions) != 1 {
				t.Fatalf("actions=%+v", actions)
			}
			got := actions[0].Detail
			if got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}
