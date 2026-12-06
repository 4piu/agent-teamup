package main

import (
	"strings"
	"testing"
)

// AT-452 T-3: the terminal menu names agents, not workers, and the agent
// manager, not the session manager or its controllers.
func TestAT452MenuTextsUseOneWord(t *testing.T) {
	dir := t.TempDir()
	run := func(fixture commandFixture) *tuiModel {
		m := newTUIModel(testCommand(t, fixture))
		m.cwd = dir
		return m
	}
	if got := run(commandFixture{Default: "not-json\n"}).workerActions(); len(got) != 1 || got[0].DisabledReason != "Couldn't read the agent list" {
		t.Fatalf("bad agent list: %+v", got)
	}
	hostsBad := run(commandFixture{Default: `{"members":[]}`, Hosts: "not-json\n"}).workerActions()
	if len(hostsBad) != 1 || hostsBad[0].DisabledReason != "Couldn't read the agent manager list" {
		t.Fatalf("bad agent manager list: %+v", hostsBad)
	}
	offline := run(commandFixture{Default: `{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed","worker":{"state":"running","host_id":"h"}}]}`, Hosts: `{"hosts":[]}`}).workerActions()
	if len(offline) != 1 || offline[0].Detail != "Agent manager offline" {
		t.Fatalf("offline badge: %+v", offline)
	}
	// A managed member the agent manager has not reported yet: its history is read, and a malformed answer is worded.
	history := run(commandFixture{Default: `{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed"}]}`, Hosts: `{"hosts":[]}`, History: "not-json\n"}).workerActions()
	if len(history) != 1 || history[0].DisabledReason != "Couldn't read the agent's history" {
		t.Fatalf("bad history: %+v", history)
	}
	paused := run(commandFixture{Default: `{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","presence":"online","activity":{"status":"idle"},"mail_paused":true}]}`, Hosts: `{"hosts":[]}`}).workerActions()
	if len(paused) != 1 || !strings.HasSuffix(paused[0].Detail, " · messages paused") {
		t.Fatalf("paused badge: %+v", paused)
	}
	m := menuFixture(t)
	m.screen = screenTypedConfirm
	m.action = tuiAction{ID: "plugin-disable"}
	view := strings.Join(strings.Fields(m.View()), " ")
	if !strings.Contains(view, "Disabling the agent manager stops its managed agents. Type yes to continue.") {
		t.Fatalf("disable prompt missing in:\n%s", view)
	}
}
