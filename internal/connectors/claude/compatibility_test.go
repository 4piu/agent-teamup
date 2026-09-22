package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type fakeTerminalSubmitter struct {
	mu        sync.Mutex
	prompts   chan string
	err       error
	submitted []string
}

func (submitter *fakeTerminalSubmitter) Submit(_ context.Context, prompt string) error {
	submitter.mu.Lock()
	submitter.submitted = append(submitter.submitted, prompt)
	submitter.mu.Unlock()
	if submitter.prompts != nil {
		submitter.prompts <- prompt
	}
	return submitter.err
}

func TestCompatibilityDriverRequiresExactHookReceipt(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	driver.timeout = time.Second
	driver.SetIdle(true)
	type result struct {
		response DriverResponse
		err      error
	}
	done := make(chan result, 1)
	go func() {
		response, executeErr := driver.Execute(context.Background(), testDeliveryID, "Do the exact task.")
		done <- result{response: response, err: executeErr}
	}()
	prompt := <-submitter.prompts
	if !strings.Contains(prompt, testDeliveryID) || driver.ObserveUserPrompt(otherSessionID, prompt) ||
		driver.ObserveUserPrompt(testSessionID, prompt+" changed") {
		t.Fatalf("unexpected envelope/receipt acceptance: %q", prompt)
	}
	if !driver.ObserveUserPrompt(testSessionID, prompt) {
		t.Fatal("exact Claude hook receipt was not accepted")
	}
	completed := <-done
	if completed.err != nil || completed.response.Outcome != "succeeded" || completed.response.ReceiptState != "user_prompt_submit" ||
		completed.response.DeliveryID != testDeliveryID || completed.response.NativeSessionID != testSessionID {
		t.Fatalf("completed = %+v", completed)
	}
}

func TestCompatibilityDriverAcceptsExactDocumentedPasteWrapper(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	driver.timeout = time.Second
	driver.SetIdle(true)
	done := make(chan error, 1)
	go func() {
		_, executeErr := driver.Execute(context.Background(), testDeliveryID, "Do the exact task.")
		done <- executeErr
	}()
	prompt := <-submitter.prompts
	wrapped := "<pasted_content id=\"1a2f\">\n" + prompt + "\n</pasted_content id=\"1a2f\">"
	if !driver.ObserveUserPrompt(testSessionID, wrapped) {
		t.Fatal("exact wrapped Claude hook receipt was not accepted")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCompatibilityDriverPreservesTerminalEffectBoundary(t *testing.T) {
	for _, test := range []struct {
		name        string
		submitErr   error
		definite    bool
		unknown     bool
		waitForHook bool
	}{
		{name: "before paste", submitErr: &DriverError{Operation: "verify", DefiniteNoEffect: true}, definite: true},
		{name: "after paste", submitErr: &DriverError{Operation: "enter", OutcomeUnknown: true}, unknown: true},
		{name: "untyped submit loss", submitErr: errors.New("lost"), unknown: true},
		{name: "hook timeout", waitForHook: true, unknown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			submitter := &fakeTerminalSubmitter{err: test.submitErr}
			driver, err := NewCompatibilityDriver(testSessionID, submitter)
			if err != nil {
				t.Fatal(err)
			}
			driver.SetIdle(true)
			if test.waitForHook {
				driver.timeout = time.Millisecond
			}
			_, executeErr := driver.Execute(context.Background(), testDeliveryID, "Do the task.")
			var failure *DriverError
			if !errors.As(executeErr, &failure) || failure.DefiniteNoEffect != test.definite || failure.OutcomeUnknown != test.unknown {
				t.Fatalf("error = %#v", executeErr)
			}
		})
	}
}

func TestCompatibilityDeliveryPumpReportsHookReceipt(t *testing.T) {
	store := deliveryFixture()
	store.started.Delivery.MethodID = CompatibilityMethodID
	store.pending[0].MethodID = CompatibilityMethodID
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	driver.SetIdle(true)
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID}}
	pump, err := NewCompatibilityDeliveryPump(room, store, driver)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- pump.ExecutePending(context.Background()) }()
	prompt := <-submitter.prompts
	if !driver.ObserveUserPrompt(testSessionID, prompt) {
		t.Fatal("exact compatibility prompt was not observed")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	outcome := store.finish[0]
	store.mu.Unlock()
	if outcome.State != "succeeded" || outcome.Code != "compatibility_prompt_observed" ||
		outcome.Result["observed_delivery_id"] != testDeliveryID || outcome.Result["native_session_id"] != testSessionID {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestCompatibilityDriverWaitsForIdleBeforeTerminalEffect(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewCompatibilityDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	driver.timeout = time.Second
	done := make(chan error, 1)
	go func() {
		_, executeErr := driver.Execute(context.Background(), testDeliveryID, "Wait until idle.")
		done <- executeErr
	}()
	select {
	case prompt := <-submitter.prompts:
		t.Fatalf("submitted while Claude was working: %q", prompt)
	case <-time.After(20 * time.Millisecond):
	}
	driver.SetIdle(true)
	prompt := <-submitter.prompts
	if !driver.ObserveUserPrompt(testSessionID, prompt) {
		t.Fatal("idle submission receipt was not accepted")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSessionMessageDriverSubmitsWhileWorkingAndNeedsExactHook(t *testing.T) {
	submitter := &fakeTerminalSubmitter{prompts: make(chan string, 1)}
	driver, err := NewSessionMessageDriver(testSessionID, submitter)
	if err != nil {
		t.Fatal(err)
	}
	driver.timeout = time.Second
	driver.SetIdle(false)
	done := make(chan error, 1)
	go func() {
		_, executeErr := driver.Execute(context.Background(), testDeliveryID, "Native active-turn message.")
		done <- executeErr
	}()
	prompt := <-submitter.prompts
	if driver.ObserveUserPrompt(testSessionID, "\n"+prompt+"\n") {
		t.Fatal("native message accepted terminal-only newline canonicalization")
	}
	if !driver.ObserveUserPrompt(testSessionID, prompt) {
		t.Fatal("exact native session-message hook was not accepted")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCompatibilityPromptMatchesDocumentedPasteWrapperOnly(t *testing.T) {
	expected := "<teamup_delivery id=\"del_123\">\nDo it.\n</teamup_delivery>"
	for _, observed := range []string{
		expected,
		"<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2f\">",
		"<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2f\">\n",
		"\n\n<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2f\">\n",
	} {
		if !matchesCompatibilityPrompt(expected, observed) {
			t.Fatalf("valid observed prompt did not match: %q", observed)
		}
	}
	for _, observed := range []string{
		"<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2e\">",
		"prefix\n<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2f\">",
		" \n<pasted_content id=\"1a2f\">\n" + expected + "\n</pasted_content id=\"1a2f\">",
		"<pasted_content id=\"1A2F\">\n" + expected + "\n</pasted_content id=\"1A2F\">",
		"<pasted_content id=\"1a2f\">\n" + expected + " changed\n</pasted_content id=\"1a2f\">",
	} {
		if matchesCompatibilityPrompt(expected, observed) {
			t.Fatalf("invalid observed prompt matched: %q", observed)
		}
	}
}

func TestTmuxSubmitterBindsInheritedPaneAndPreservesEffectBoundary(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "tmux")
	logPath := filepath.Join(directory, "calls.log")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$1" >> "$TEAMUP_TEST_TMUX_LOG"
case "$1" in
  display-message)
    printf '%%7\t%s\n' "$TEAMUP_TEST_CONNECTOR_PID"
    ;;
  load-buffer)
    /usr/bin/cat >/dev/null
    ;;
  paste-buffer)
    [ "${TEAMUP_TEST_TMUX_FAIL-}" != paste-buffer ]
    ;;
  send-keys)
    [ "${TEAMUP_TEST_TMUX_FAIL-}" != send-keys ]
    ;;
  delete-buffer)
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMUX", filepath.Join(directory, "socket")+",1,0")
	t.Setenv("TMUX_PANE", "%7")
	t.Setenv("TEAMUP_TEST_TMUX_LOG", logPath)
	t.Setenv("TEAMUP_TEST_CONNECTOR_PID", strconv.Itoa(os.Getpid()))
	submitter, err := NewTmuxSubmitterFromEnvironment(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := submitter.Submit(context.Background(), "exact prompt"); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil || string(calls) != "display-message\ndisplay-message\nload-buffer\npaste-buffer\nsend-keys\n" {
		t.Fatalf("calls = %q, err=%v", calls, err)
	}
	t.Setenv("TEAMUP_TEST_TMUX_FAIL", "paste-buffer")
	err = submitter.Submit(context.Background(), "uncertain prompt")
	var failure *DriverError
	if !errors.As(err, &failure) || failure.DefiniteNoEffect || !failure.OutcomeUnknown {
		t.Fatalf("paste failure = %#v", err)
	}
}

func TestTmuxSubmitterRejectsUnboundEnvironment(t *testing.T) {
	for _, pane := range []string{"", "7", "%wrong"} {
		t.Run(pane, func(t *testing.T) {
			values := map[string]string{"TMUX": "socket", "TMUX_PANE": pane}
			if _, err := NewTmuxSubmitterFromEnvironment(func(name string) string { return values[name] }); err == nil {
				t.Fatal("unbound tmux environment was accepted")
			}
		})
	}
}
