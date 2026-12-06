package claude

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func limitFixture(t *testing.T, mode, transcript, record string) (string, []string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return executable, append(os.Environ(), "TEAMUP_CLAUDE_LIMIT_FIXTURE="+mode, "TEAMUP_CLAUDE_TEST_TRANSCRIPT="+transcript, "TEAMUP_CLAUDE_TEST_RECORD="+record)
}

func runClaudeLimitFixture(mode string) int {
	record := os.Getenv("TEAMUP_CLAUDE_TEST_RECORD")
	if mode == "mark-start" {
		if err := os.WriteFile(record, nil, 0o600); err != nil {
			return 1
		}
		return 0
	}
	if mode == "descendant" {
		time.Sleep(time.Hour)
		return 0
	}
	appendRecord := func() error {
		data, err := os.ReadFile(record)
		if err != nil {
			return err
		}
		file, err := os.OpenFile(os.Getenv("TEAMUP_CLAUDE_TEST_TRANSCRIPT"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		defer file.Close()
		_, err = file.Write(data)
		return err
	}
	if mode == "app-records-refusal-at-startup" && appendRecord() != nil {
		return 1
	}
	session := scriptedSession
	if mode == "malformed-alive" {
		session = defaultFixtureSession
	}
	fmt.Printf("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":%q}\n", session)
	var prompt struct{ UUID string }
	if err := json.NewDecoder(bufio.NewReader(os.Stdin)).Decode(&prompt); err != nil {
		return 1
	}
	if mode == "malformed-alive" {
		executable, err := os.Executable()
		if err != nil {
			return 1
		}
		child := exec.Command(executable)
		child.Env = append(os.Environ(), "TEAMUP_CLAUDE_LIMIT_FIXTURE=descendant")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err = child.Start(); err != nil {
			return 1
		}
		fmt.Println("{")
		time.Sleep(time.Hour)
		return 0
	}
	if mode == "first-turn-refuses" && appendRecord() != nil {
		return 1
	}
	fmt.Printf("{\"type\":\"result\",\"user_message_uuid\":%q,\"session_id\":%q,\"is_error\":false}\n", prompt.UUID, session)
	time.Sleep(time.Hour)
	return 0
}
