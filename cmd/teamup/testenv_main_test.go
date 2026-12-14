package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
	"github.com/mattn/go-isatty"
)

const commandFixtureEnv = "TEAMUP_CMD_TEAMUP_TEST_HELPER"

type commandFixture struct {
	ReportInvocation bool                 `json:"report_invocation,omitempty"`
	Default          string               `json:"default,omitempty"`
	Stderr           string               `json:"stderr,omitempty"`
	Hosts            string               `json:"hosts,omitempty"`
	History          string               `json:"history,omitempty"`
	Exit             int                  `json:"exit,omitempty"`
	Sleep            bool                 `json:"sleep,omitempty"`
	Bytes            int                  `json:"bytes,omitempty"`
	Interrupt        bool                 `json:"interrupt,omitempty"`
	WriteStatus      bool                 `json:"write_status,omitempty"`
	Cases            []commandFixtureCase `json:"cases,omitempty"`
}

type commandFixtureCase struct {
	Contains string `json:"contains"`
	Output   string `json:"output,omitempty"`
	Exit     int    `json:"exit,omitempty"`
}

func TestMain(m *testing.M) {
	if raw := os.Getenv(commandFixtureEnv); raw != "" {
		os.Exit(runCommandFixture(raw))
	}
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}

type commandInvocation struct {
	Args      []string
	Directory string
	Terminal  bool
}

func runCommandFixture(raw string) int {
	var fixture commandFixture
	if err := json.Unmarshal([]byte(raw), &fixture); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if fixture.ReportInvocation {
		dir, _ := os.Getwd()
		terminal := isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsTerminal(os.Stderr.Fd())
		_ = json.NewEncoder(os.Stdout).Encode(commandInvocation{Args: os.Args[1:], Directory: dir, Terminal: terminal})
		return 0
	}
	if fixture.Interrupt {
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		defer signal.Stop(interrupts)
		<-interrupts
		if fixture.Exit != 0 {
			return fixture.Exit
		}
		return 7
	}
	if fixture.Sleep {
		time.Sleep(30 * time.Second)
	}
	if fixture.Bytes > 0 {
		_, _ = io.CopyN(os.Stdout, strings.NewReader(strings.Repeat("x", fixture.Bytes)), int64(fixture.Bytes))
		return fixture.Exit
	}
	output := fixture.Default
	exit := fixture.Exit
	joined := strings.Join(os.Args[1:], " ")
	for _, candidate := range fixture.Cases {
		if strings.Contains(joined, candidate.Contains) {
			output = candidate.Output
			exit = candidate.Exit
			break
		}
	}
	for _, arg := range os.Args[1:] {
		switch arg {
		case "hosts":
			output = fixture.Hosts
		case "history":
			output = fixture.History
		}
	}
	if fixture.WriteStatus {
		if path := os.Getenv("STATUS_OUT"); path != "" {
			_ = os.WriteFile(path, []byte(output), 0o600)
		}
	}
	_, _ = io.WriteString(os.Stdout, output)
	_, _ = io.WriteString(os.Stderr, fixture.Stderr)
	return exit
}

func testCommand(t *testing.T, fixture commandFixture) string {
	t.Helper()
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(commandFixtureEnv, string(raw))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func copyTestCommand(t *testing.T, path string, fixture commandFixture) {
	t.Helper()
	source := testCommand(t, fixture)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func programName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
