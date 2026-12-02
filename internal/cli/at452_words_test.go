package cli

import (
	"bytes"
	"strings"
	"testing"
)

// AT-452 T-3: the plugin disable texts name the agent manager, not the session
// manager or its controllers; the operator inbox error and the key failure text
// carry no mailbox or idempotency word.
func TestAT452PluginDisableAndInboxTexts(t *testing.T) {
	if _, _, err := parsePluginDisable([]string{"fixture.service", "--yes"}); err == nil || err.Error() != "--yes is only used when turning off the agent manager" {
		t.Fatalf("--yes error = %v", err)
	}
	var out, errs bytes.Buffer
	if code := runPlugin([]string{"disable", "teamup.session-manager"}, strings.NewReader(""), &out, &errs); code == ExitOK ||
		!strings.Contains(errs.String(), "turning off the agent manager stops its managed agents. Conversations and history are kept. Confirm in a terminal or pass --yes") {
		t.Fatalf("code=%d err=%q", code, errs.String())
	}
	if _, err := mailboxPath(chatSession{}); err == nil || err.Error() != "the operator session has no human member, so it has no messages" {
		t.Fatalf("inbox error = %v", err)
	}
}
