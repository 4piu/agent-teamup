package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverRuntimeAcceptsOnlyHealthyStableDocuments(t *testing.T) {
	project := t.TempDir()
	for _, state := range []string{"running", "idle_grace"} {
		t.Run(state, func(t *testing.T) {
			tool := discoveryScript(t, `{"project_id":"prj_00000000000000000000000000","state":"`+state+`","pid":42,"socket_path":"/tmp/server.sock","on_demand":true,"manual_hold":false,"presence_demand":false}`)
			value, err := discoverRuntime(tool, project)
			if err != nil || value.State != state {
				t.Fatalf("discoverRuntime() = %#v, %v", value, err)
			}
		})
	}
	for name, document := range map[string]string{
		"starting":      `{"project_id":"prj_00000000000000000000000000","state":"starting","pid":42,"socket_path":"/tmp/server.sock","on_demand":true,"manual_hold":false,"presence_demand":false}`,
		"unknown field": `{"project_id":"prj_00000000000000000000000000","state":"running","pid":42,"socket_path":"/tmp/server.sock","on_demand":true,"manual_hold":false,"presence_demand":false,"secret":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := discoverRuntime(discoveryScript(t, document), project); err == nil {
				t.Fatal("discoverRuntime accepted unsafe document")
			}
		})
	}
}

func discoveryScript(t *testing.T, document string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "teamup")
	data := []byte("#!/bin/sh\nprintf '%s\\n' '" + document + "'\n")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
