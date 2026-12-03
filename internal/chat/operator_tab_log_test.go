package chat

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
)

// AT-473 OL-4: each person-tab admission logs its connection, the tab and the
// connection it replaces ("none" for the first), and never a handle.
func TestPersonTabAdmissionLogsWhatItReplaces(t *testing.T) {
	room := newRoomFixture(t)
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	key := session.HumanKey{Client: "wcl_logtest", Tab: "0123456789abcdef0123456789abcdef"}
	first, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := room.repo.IssueOperatorSession(room.ctx, true, key)
	if err != nil {
		t.Fatal(err)
	}
	other, err := room.repo.IssueOperatorSession(room.ctx, true, session.HumanKey{Client: "wcl_logtest", Tab: "0123456789abcdef0123456789abcdee"})
	if err != nil {
		t.Fatal(err)
	}
	text := logs.String()
	for _, want := range []string{
		"operator session " + first.Session.ConnectionID + " for client wcl_logtest tab " + key.Tab + " replaces none",
		"operator session " + second.Session.ConnectionID + " for client wcl_logtest tab " + key.Tab + " replaces " + first.Session.ConnectionID,
		"operator session " + other.Session.ConnectionID + " for client wcl_logtest tab 0123456789abcdef0123456789abcdee replaces none",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("log lacks %q:\n%s", want, text)
		}
	}
	for _, issued := range []session.Issued{first, second, other} {
		if strings.Contains(text, string(issued.Handle)) {
			t.Fatal("the log carries a session handle")
		}
	}
}
