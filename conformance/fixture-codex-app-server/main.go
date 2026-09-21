package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	stateDir := flag.String("state-dir", "", "absolute private directory for fixture state")
	scenarioPath := flag.String("scenario", "", "optional absolute path to a fixture scenario")
	flag.Parse()
	appServerMode := flag.NArg() == 1 && flag.Arg(0) == "app-server"
	if appServerMode && *stateDir == "" {
		*stateDir = os.Getenv("CODEX_HOME")
		*scenarioPath = os.Getenv("TEAMUP_FIXTURE_CODEX_SCENARIO")
	}
	if (!appServerMode && flag.NArg() != 0) || *stateDir == "" {
		fmt.Fprintln(os.Stderr, "usage: fixture-codex-app-server --state-dir PATH [--scenario PATH] | app-server")
		os.Exit(2)
	}
	scenario, err := loadScenario(*scenarioPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture scenario rejected")
		os.Exit(1)
	}
	ledger, err := openLedger(*stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture state rejected")
		os.Exit(1)
	}
	server := newServer(ledger, scenario, os.Stdin, os.Stdout)
	if err := server.run(); err != nil {
		fmt.Fprintln(os.Stderr, "fixture protocol failed")
		os.Exit(1)
	}
}
