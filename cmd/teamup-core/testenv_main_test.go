package main

import (
	"os"
	"testing"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	code := m.Run()
	removeTestTeamupManager()
	os.Exit(code)
}
