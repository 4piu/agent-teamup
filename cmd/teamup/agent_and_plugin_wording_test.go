package main

import "testing"

func TestMenuUsesAgentAndConnectorNames(t *testing.T) {
	m := menuFixture(t)
	m.data.room.State = "running"
	read := func(fixture commandFixture) tuiSnapshot {
		m.executable = testCommand(t, fixture)
		snapshot := m.data
		readTUIAgents(m.executable, m.cwd, &snapshot)
		return snapshot
	}
	if got := read(commandFixture{Default: "not-json"}); got.agentsErr == nil {
		t.Fatal("malformed agent list was accepted")
	}
	if got := read(commandFixture{Default: `{"members":[]}`, Hosts: "not-json"}); got.agentsErr == nil {
		t.Fatal("malformed agent manager list was accepted")
	}
	if got := read(commandFixture{Default: `{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed"}]}`, Hosts: `{"hosts":[]}`, History: "not-json"}); got.agentsErr == nil {
		t.Fatal("malformed agent history was accepted")
	}

	m.data = read(commandFixture{Default: `{"members":[
		{"id":"person","kind":"human","display_name":"Person"},
		{"id":"gone","kind":"agent","display_name":"Gone","membership":"dismissed"},
		{"id":"worker","kind":"agent","display_name":"Dev","control_mode":"managed","worker":{"state":"running","host_id":"h"}},
		{"id":"own","kind":"agent","display_name":"Code","presence":"online","activity":{"status":"idle"},"mail_paused":true}
	]}`, Hosts: `{"hosts":[]}`})
	m.tab = agentsTab
	rows := m.rows()
	if rows[0].id != "own" || rows[0].value+rows[0].suffix != "Idle · messages paused" || rows[1].id != "worker" || rows[1].value != "Agent manager offline" || len(rows) != 4 {
		t.Fatalf("agent list: %#v", rows)
	}
}
