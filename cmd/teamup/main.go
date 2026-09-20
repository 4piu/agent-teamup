package main

import (
	"os"

	"github.com/4piu/agent-teamup/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}
