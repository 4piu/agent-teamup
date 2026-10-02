package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverRuntimeAcceptsOnlyHealthyStableDocuments(t *testing.T) {
	project := t.TempDir()
	for _, state := range []string{"running", "idle_grace"} {
		t.Run(state, func(t *testing.T) {
			tool := discoveryScript(t, fmt.Sprintf(`{"project_id":"prj_00000000000000000000000000","state":"%s","pid":42,"socket_path":"@teamup-v1-u%d-prj_00000000000000000000000000","compatibility":"compatible","reachable":true,"live_data_available":true,"on_demand":true,"manual_hold":false,"presence_demand":false}`, state, os.Geteuid()))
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
