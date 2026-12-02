package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AT-452 T-3: the terminal menu names agents, not workers, and the agent
// manager, not the session manager or its controllers.
func TestAT452MenuTextsUseOneWord(t *testing.T) {
	dir := t.TempDir()
	run := func(script string) *tuiModel {
		exe := filepath.Join(dir, "fake-teamup")
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		m := newTUIModel(exe)
		m.cwd = dir
		return m
	}
	if got := run(`echo not-json`).workerActions(); len(got) != 1 || got[0].DisabledReason != "Couldn't read the agent list" {
		t.Fatalf("bad agent list: %+v", got)
	}
	hostsBad := run(`if [ "$2" = hosts ]; then echo not-json; else echo '{"members":[]}'; fi`).workerActions()
	if len(hostsBad) != 1 || hostsBad[0].DisabledReason != "Couldn't read the agent manager list" {
		t.Fatalf("bad agent manager list: %+v", hostsBad)
	}
	offline := run(`if [ "$2" = hosts ]; then echo '{"hosts":[]}'; else echo '{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed","worker":{"state":"running","host_id":"h"}}]}'; fi`).workerActions()
	if len(offline) != 1 || offline[0].Detail != "Agent manager offline" {
		t.Fatalf("offline badge: %+v", offline)
	}
	// A managed member the agent manager has not reported yet: its history is read, and a malformed answer is worded.
	history := run(`case "$2" in hosts) echo '{"hosts":[]}';; history) echo not-json;; *) echo '{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","control_mode":"managed"}]}';; esac`).workerActions()
	if len(history) != 1 || history[0].DisabledReason != "Couldn't read the agent's history" {
		t.Fatalf("bad history: %+v", history)
	}
	paused := run(`if [ "$2" = hosts ]; then echo '{"hosts":[]}'; else echo '{"members":[{"id":"mem_w","kind":"agent","display_name":"Dev","presence":"online","activity":{"status":"idle"},"mail_paused":true}]}'; fi`).workerActions()
	if len(paused) != 1 || !strings.HasSuffix(paused[0].Detail, " · messages paused") {
		t.Fatalf("paused badge: %+v", paused)
	}
	m := menuFixture()
	m.screen = screenTypedConfirm
	m.action = tuiAction{ID: "plugin-disable"}
	view := strings.Join(strings.Fields(m.View()), " ")
	if !strings.Contains(view, "Turning off the agent manager stops its managed agents. Type yes to continue.") {
		t.Fatalf("disable prompt missing in:\n%s", view)
	}
}
