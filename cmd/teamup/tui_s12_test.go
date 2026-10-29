package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestS12TUIWorkerUsesMemberAndBadge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "teamup")
	script := `#!/bin/sh
if [ "$2" = hosts ]; then
 echo '{"hosts":[{"host_id":"svc_host","display_name":"Machine","adapters":[]}]}'
else
 echo '{"members":[{"id":"mem_worker","kind":"agent","display_name":"Developer","control_mode":"managed","mail_paused":false,"worker":{"state":"running","sub_state":"busy","host_id":"svc_host"}}]}'
fi
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	m := newTUIModel(path)
	m.cwd = dir
	actions := m.workerActions()
	if len(actions) != 1 || actions[0].Label != "Developer" || !strings.Contains(actions[0].Detail, "Working") {
		t.Fatalf("actions=%+v", actions)
	}
	m.selectPurpose = "worker"
	m.chooseSelected(actions[0])
	if m.formBinding != "mem_worker" {
		t.Fatalf("selected %q", m.formBinding)
	}
}

func TestS12TUIPanelActionsRespectHostAndOwnership(t *testing.T) {
	for _, tc := range []struct {
		selected tuiAction
		want     string
	}{
		{tuiAction{Managed: true}, "pause,start,stop,clear,compact,stop-task,model,remove"},
		{tuiAction{Managed: true, HostOffline: true}, "pause,remove"},
		{tuiAction{MailPaused: true}, "resume,remove"},
	} {
		actions := workerPanelActions("mem_worker", tc.selected)
		ids := []string{}
		for _, action := range actions {
			ids = append(ids, action.ID)
			if len(action.Argv) > 0 && (action.Argv[0] != "worker" || action.Argv[2] != "mem_worker") {
				t.Fatalf("old route: %v", action.Argv)
			}
		}
		if strings.Join(ids, ",") != tc.want {
			t.Fatalf("%+v => %v", tc.selected, ids)
		}
	}
	argv, err := configureWorkerArgv("mem_worker", "sonnet", "high")
	if err != nil || strings.Join(argv, " ") != "worker model mem_worker --model sonnet --effort high" {
		t.Fatalf("%v %v", argv, err)
	}
	m := newTUIModel("/bin/false")
	m.status.Initialized = true
	m.screen = screenHome
	if !strings.Contains(m.View(), "Add workers from the web page, or with teamup worker create.") {
		t.Fatal("missing creation guidance")
	}
	for _, action := range fixedHomeActions(m.status) {
		if action.ID == "spawn" {
			t.Fatal("retired spawn offered")
		}
	}
}
