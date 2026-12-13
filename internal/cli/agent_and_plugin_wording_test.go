package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The plugin disable texts name the agent manager, not the session
// manager or its controllers; the operator inbox error and the key failure text
// carry no mailbox or idempotency word.
func TestPluginDisableAndInboxEmptyText(t *testing.T) {
	if _, _, err := parsePluginDisable([]string{"fixture.service", "--yes"}); err == nil || err.Error() != "--yes is only used when disabling the agent manager" {
		t.Fatalf("--yes error = %v", err)
	}
	var out, errs bytes.Buffer
	if code := runPlugin(t.Context(), []string{"disable", "teamup.session-manager"}, strings.NewReader(""), &out, &errs); code == ExitOK ||
		!strings.Contains(errs.String(), "disabling the agent manager stops its managed agents. Conversations and history are kept. Confirm in a terminal or pass --yes") {
		t.Fatalf("code=%d err=%q", code, errs.String())
	}
	if _, err := mailboxPath(chatSession{}); err == nil || err.Error() != "the operator session has no human member, so it has no messages" {
		t.Fatalf("inbox error = %v", err)
	}
}

// Show words a message that is not the caller's like seen does,
// in the terminal only; JSON keeps the API's own error. It runs the whole
// command, so removing the translation from the show branch fails it.
func TestShowInaccessibleMessageUsesMissingMessageText(t *testing.T) {
	missing := `{"error":{"code":"not_found","message":"resource was not found","details":{}}}`
	run := func(args ...string) error {
		transport := &sequenceTransport{steps: []transportStep{{status: http.StatusNotFound, body: missing}, {status: http.StatusNoContent}}}
		client := &chatAPIClient{http: &http.Client{Transport: transport}}
		options, err := parseChat(append([]string{"show", testOtherMessageID}, args...))
		if err != nil {
			t.Fatal(err)
		}
		return runFiniteChatWithSession(context.Background(), client, options, strings.NewReader(""), io.Discard, chatSession{Handle: "secret"})
	}
	human := run()
	var api *cliAPIError
	if human == nil || human.Error() != testOtherMessageID+": not among your messages" || !errors.As(human, &api) || api.Code != "not_found" || api.Status != http.StatusNotFound {
		t.Fatalf("human error = %v", human)
	}
	if asJSON := run("--json"); asJSON == nil || asJSON.Error() != "resource was not found" {
		t.Fatalf("json error = %v", asJSON)
	}
}
