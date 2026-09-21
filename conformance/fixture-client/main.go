// Command fixture-client is an independently built consumer of Teamup's
// registered-client bootstrap. It intentionally imports no Teamup package.
package main

import (
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

const (
	bootstrapEnvironment = "TEAMUP_CLIENT_BOOTSTRAP_FD"
	maximumBootstrap     = 64 << 10
)

type outputDocument struct {
	Bootstrap   json.RawMessage `json:"bootstrap"`
	BootstrapFD string          `json:"bootstrap_fd"`
	Environment string          `json:"environment"`
	PID         int             `json:"pid"`
}

func main() {
	if len(os.Args) != 3 || os.Args[1] == "" {
		os.Exit(2)
	}
	fd, err := strconv.Atoi(os.Getenv(bootstrapEnvironment))
	if err != nil || fd != 3 {
		os.Exit(3)
	}
	bootstrap := os.NewFile(uintptr(fd), "teamup-client-bootstrap")
	if bootstrap == nil {
		os.Exit(4)
	}
	data, err := io.ReadAll(io.LimitReader(bootstrap, maximumBootstrap+1))
	closeErr := bootstrap.Close()
	if err != nil || closeErr != nil || len(data) == 0 || len(data) > maximumBootstrap || !json.Valid(data) {
		os.Exit(5)
	}
	document, err := json.Marshal(outputDocument{
		Bootstrap:   append(json.RawMessage(nil), data...),
		BootstrapFD: os.Getenv(bootstrapEnvironment),
		Environment: strings.Join(os.Environ(), "\n"), PID: os.Getpid(),
	})
	if err != nil {
		os.Exit(6)
	}
	temporary := os.Args[1] + ".tmp"
	if err := os.WriteFile(temporary, document, 0o600); err != nil {
		os.Exit(7)
	}
	if err := os.Rename(temporary, os.Args[1]); err != nil {
		os.Exit(8)
	}
	switch os.Args[2] {
	case "exit":
		return
	case "wait":
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
		<-signals
		return
	default:
		os.Exit(9)
	}
}
