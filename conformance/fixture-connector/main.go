package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	teamup := flag.String("teamup", "teamup", "path to the built teamup executable")
	project := flag.String("project", "", "project path used for public runtime discovery")
	stateDir := flag.String("state-dir", "", "private fixture ledger directory")
	flag.Parse()
	if flag.NArg() != 0 || *project == "" || *stateDir == "" {
		fmt.Fprintln(os.Stderr, "usage: fixture-connector --teamup PATH --project PATH --state-dir PATH")
		os.Exit(2)
	}
	fixture, err := newFixture(*teamup, *project, *stateDir, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture initialization failed")
		os.Exit(1)
	}
	if err := fixture.run(); err != nil {
		fmt.Fprintln(os.Stderr, "fixture control protocol failed")
		os.Exit(1)
	}
}
