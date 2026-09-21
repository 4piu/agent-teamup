package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "queue" {
		os.Exit(runQueue(os.Args[2:]))
	}
	stateDir := flag.String("state-dir", "", "absolute private directory for fixture state")
	scenarioPath := flag.String("scenario", "", "optional absolute path to a fixture scenario")
	flag.Parse()
	appServerMode := flag.NArg() == 1 && flag.Arg(0) == "app-server"
	if appServerMode && *stateDir == "" {
		*stateDir = os.Getenv("CODEX_HOME")
		*scenarioPath = os.Getenv("TEAMUP_FIXTURE_CODEX_SCENARIO")
		if *scenarioPath == "" && *stateDir != "" {
			candidate := filepath.Join(*stateDir, "scenario.json")
			if _, err := os.Stat(candidate); err == nil {
				*scenarioPath = candidate
			}
		}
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

func runQueue(arguments []string) int {
	flags := flag.NewFlagSet("queue", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	threadID := flags.String("thread", "", "exact Codex thread ID")
	message := flags.String("message", "", "message to queue")
	if err := flags.Parse(arguments); err != nil || flags.NArg() != 0 || !canonicalID.MatchString(*threadID) || *message == "" {
		fmt.Fprintln(os.Stderr, "usage: fixture-codex-app-server queue --thread UUID --message TEXT")
		return 2
	}
	stateDir := os.Getenv("CODEX_HOME")
	ledger, err := openLedger(stateDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture state rejected")
		return 1
	}
	threads, err := ledger.threads()
	if err != nil || threads[*threadID] == nil || !threads[*threadID].Durable {
		fmt.Fprintln(os.Stderr, "thread not found")
		return 1
	}
	started, err := ledger.append(ledgerEvent{Kind: "queue_started", ThreadID: *threadID})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture queue ledger failed")
		return 1
	}
	blockPath := filepath.Join(stateDir, "block-queue")
	if _, err = os.Stat(blockPath); err == nil {
		releasePath := filepath.Join(stateDir, "release-queue")
		for {
			if _, releaseErr := os.Stat(releasePath); releaseErr == nil {
				break
			} else if !os.IsNotExist(releaseErr) {
				fmt.Fprintln(os.Stderr, "fixture queue gate failed")
				return 1
			}
			time.Sleep(10 * time.Millisecond)
		}
	} else if !os.IsNotExist(err) {
		fmt.Fprintln(os.Stderr, "fixture queue gate failed")
		return 1
	}
	accepted, err := ledger.append(ledgerEvent{Kind: "queue_accepted", ThreadID: *threadID})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture queue ledger failed")
		return 1
	}
	submissionID := fmt.Sprintf("fixture-queue-%d-%d", started.Sequence, accepted.Sequence)
	fmt.Printf("Queued message %s for thread %s.\n", submissionID, *threadID)
	return 0
}
