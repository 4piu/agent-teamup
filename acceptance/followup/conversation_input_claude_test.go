//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Typing into a managed Claude Code conversation through the real session
// manager host, with fake-claude as the app. No model is called.
//
// Run: go test -tags 'acceptance workerhost' -count=1 -timeout 30m -run '^TestConversationInputManagedClaude' -v ./acceptance/followup

func (h *managedRealHost) ciSend(t *testing.T, member, key, text string) apiResult {
	t.Helper()
	res := (&managedRoom{f: h.f, owner: h.owner}).ciRequest(http.MethodPost, ciSendPath(member), key, map[string]any{"text": text})
	if res.err != nil {
		t.Fatalf("send %q: %v", text, res.err)
	}
	return res.res
}

// userFrames returns the text of every user frame the app took, oldest first.
func (h *managedRealHost) userFrames() []string {
	h.f.t.Helper()
	files, _ := filepath.Glob(filepath.Join(h.records, "user-*.json"))
	var out []string
	for _, file := range files {
		data, _ := os.ReadFile(file)
		var frame struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(data, &frame) != nil {
			continue
		}
		var text string
		if json.Unmarshal(frame.Message.Content, &text) != nil {
			text = string(frame.Message.Content)
		}
		out = append(out, text)
	}
	return out
}

func (h *managedRealHost) countFrames(contains string) int {
	n := 0
	for _, text := range h.userFrames() {
		if strings.Contains(text, contains) {
			n++
		}
	}
	return n
}

type ciItem struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

func (h *managedRealHost) conversationItems(t *testing.T, member string) []ciItem {
	t.Helper()
	res := h.f.do(http.MethodGet, "/v1/workers/"+member+"/conversation", h.owner, nil)
	var page struct {
		Items []ciItem `json:"items"`
	}
	res.decode(t, &page)
	if res.Status != http.StatusOK {
		t.Fatalf("conversation = %d %s", res.Status, res.Body)
	}
	return page.Items
}

func (h *managedRealHost) waitItem(t *testing.T, member, kind, text string) []ciItem {
	t.Helper()
	var items []ciItem
	h.f.waitFor(30*time.Second, func() bool {
		items = h.conversationItems(t, member)
		for _, item := range items {
			if item.Kind == kind && strings.TrimSpace(item.Text) == text {
				return true
			}
		}
		return false
	}, "a "+kind+" item reading "+text)
	return items
}

func TestConversationInputManagedClaude(t *testing.T) {
	h := newManagedRealHost(t)
	c := h.create("typed-claude", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	db := (&managedRoom{f: h.f}).ciDB(t)
	messages := ciCount(t, db, "SELECT count(*) FROM messages")

	// The list is the app's own, read from its initialize answer before any turn.
	res := (&managedRoom{f: h.f, owner: h.owner}).ciRequest(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	if res.err != nil {
		t.Fatal(res.err)
	}
	var list struct {
		Commands []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Hint        string `json:"hint"`
			Turn        *bool  `json:"turn"`
		} `json:"commands"`
	}
	res.res.decode(t, &list)
	names := make([]string, 0, len(list.Commands))
	for _, command := range list.Commands {
		names = append(names, command.Name)
		if command.Turn != nil || command.Hint != "" || command.Description == "" {
			t.Errorf("Claude Code's /%s: description set, hint empty, turn null; got %+v", command.Name, command)
		}
	}
	if res.res.Status != http.StatusOK || strings.Join(names, ",") != "history-probe,usage,compact" {
		t.Fatalf("the list is the app's commands in its order: %d %s", res.res.Status, res.res.Body)
	}
	if len(h.userFrames()) != 0 {
		t.Errorf("listing commands gives the app no input: %v", h.userFrames())
	}

	// Plain text is one user input, once per key, and never a room delivery.
	sent := h.ciSend(t, c.MemberID, "claude-plain-1", "hello from the box")
	if sent.Status != http.StatusOK || !ciJSONEqual(string(sent.Body), `{"outcome":"sent","reply":null}`) {
		t.Fatalf("plain text answers sent: %d %s", sent.Status, sent.Body)
	}
	h.f.waitFor(20*time.Second, func() bool { return h.countFrames("hello from the box") == 1 }, "the app to take the typed text")
	if again := h.ciSend(t, c.MemberID, "claude-plain-1", "hello from the box"); again.Status != http.StatusOK || !strings.Contains(string(again.Body), `"sent"`) {
		t.Errorf("the replay answers the same: %d %s", again.Status, again.Body)
	}
	time.Sleep(2 * time.Second)
	if n := h.countFrames("hello from the box"); n != 1 {
		t.Errorf("one key types the text once, the app took it %d times", n)
	}

	// A typed built-in: recorded under its canonical name with its own output,
	// and the caveat row never shows.
	if res := h.ciSend(t, c.MemberID, "claude-cost-1", "/cost"); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"sent"`) {
		t.Fatalf("/cost answers sent: %d %s", res.Status, res.Body)
	}
	items := h.waitItem(t, c.MemberID, "prompt", "/usage")
	h.waitItem(t, c.MemberID, "reply", "Usage: subscription plan, 3 turns")
	items = h.conversationItems(t, c.MemberID)
	for _, item := range items {
		if strings.Contains(item.Text, "local-command") || strings.Contains(item.Text, "Caveat") {
			t.Errorf("a local command's wrapper or caveat shows in the conversation: %+v", item)
		}
	}

	// A project command: its marker and its reply; the expanded prompt stays hidden.
	if res := h.ciSend(t, c.MemberID, "claude-project-1", "/history-probe"); res.Status != http.StatusOK {
		t.Fatalf("/history-probe: %d %s", res.Status, res.Body)
	}
	h.waitItem(t, c.MemberID, "prompt", "/history-probe")
	h.waitItem(t, c.MemberID, "reply", "PROJECT_COMMAND_REPLY")
	for _, item := range h.conversationItems(t, c.MemberID) {
		if strings.Contains(item.Text, "Reply exactly") {
			t.Errorf("a project command's expanded prompt shows: %+v", item)
		}
	}

	// Busy: Claude Code queues the text behind the open turn.
	if res := h.ciSend(t, c.MemberID, "claude-hold-1", "(HOLD) a long turn"); res.Status != http.StatusOK {
		t.Fatalf("starting a long turn: %d %s", res.Status, res.Body)
	}
	h.f.waitFor(20*time.Second, func() bool { return h.countFrames("(HOLD)") == 1 }, "the long turn to start")
	queued := h.ciSend(t, c.MemberID, "claude-queued-1", "typed while busy")
	if queued.Status != http.StatusOK || !strings.Contains(string(queued.Body), `"sent"`) {
		t.Errorf("Claude Code queues a send behind a running turn: %d %s", queued.Status, queued.Body)
	}
	_ = os.WriteFile(filepath.Join(h.records, "release"), nil, 0o600)

	// Nothing was a room message.
	if got := ciCount(t, db, "SELECT count(*) FROM messages"); got != messages {
		t.Errorf("messages %d -> %d: typing writes no message", messages, got)
	}

	// Delivery isolation: typed input emitted no landing; a normal message still
	// lands with its own receipt, and that is the only landing the connector traces.
	h.f.waitFor(60*time.Second, func() bool { st, sub, _ := h.workerStates(c.MemberID); return st == "running" && sub == "idle" }, "the long turn to end")
	var cfg struct {
		Revision string `json:"revision"`
	}
	h.f.do(http.MethodGet, "/v1/config", h.owner, nil).decode(t, &cfg)
	if put := h.f.do(http.MethodPut, "/v1/config/settings", h.owner, map[string]any{"expected_revision": cfg.Revision, "values": map[string]any{"normal_delay_ms": 0}}); put.Status != http.StatusOK {
		t.Fatalf("fixture precondition: normal_delay_ms 0: %d %s", put.Status, put.Body)
	}
	before := h.batchLines(c.MemberID)
	if len(before) != 0 {
		t.Errorf("typed input emitted reads or landings to the connector: %v", before)
	}
	channel := h.f.channelID(h.owner)
	mail := h.f.post(h.f.sender(), channel, c.MemberID, "a normal message after typing", nil)
	h.f.waitFor(60*time.Second, func() bool { return h.seenBy(mail.ID, c.MemberID) }, "the normal message to get its receipt from the worker")
	var seq string
	var doc struct {
		Sequence json.Number `json:"accepted_sequence"`
		Message  struct {
			Sequence json.Number `json:"accepted_sequence"`
		} `json:"message"`
	}
	h.f.do(http.MethodGet, "/v1/messages/"+mail.ID, h.owner, nil).decode(t, &doc)
	if seq = doc.Sequence.String(); seq == "" {
		seq = doc.Message.Sequence.String()
	}
	if seq == "" {
		t.Fatalf("fixture precondition: the message's accepted sequence")
	}
	read := regexp.MustCompile(`^\S+ read 1 messages through ` + seq + `, batch (bat_[0-9a-z]+)$`)
	var batch string
	h.f.waitFor(30*time.Second, func() bool {
		for _, line := range h.batchLines(c.MemberID) {
			if m := read.FindStringSubmatch(line); m != nil {
				batch = m[1]
			}
		}
		return batch != ""
	}, "the connector's read of the normal message")
	h.f.waitFor(30*time.Second, func() bool {
		for _, line := range h.batchLines(c.MemberID) {
			if strings.Contains(line, " land_started "+batch+", delivered through ") && strings.HasSuffix(line, " delivered through "+seq) {
				return true
			}
		}
		return false
	}, "the normal message's landing started")
	// Exactly one start, of that batch, through that sequence.
	starts := 0
	for _, line := range h.batchLines(c.MemberID) {
		if strings.Contains(line, " land_started ") {
			starts++
			if !(strings.Contains(line, " land_started "+batch+", delivered through ") && strings.HasSuffix(line, " delivered through "+seq)) {
				t.Errorf("the one landing start is of the normal message's batch %s through %s: %s", batch, seq, line)
			}
		}
	}
	if starts != 1 {
		t.Errorf("exactly one landing start, got %d", starts)
	}
	// Every read and landing record is of that one batch, and none is dropped.
	for _, line := range h.batchLines(c.MemberID) {
		if !strings.Contains(line, batch) || strings.Contains(line, " land_dropped ") {
			t.Errorf("the connector's records are all of the normal message's batch %s, none dropped: %s", batch, line)
		}
	}
}

func (h *managedRealHost) workerStates(member string) (state, sub string, doc map[string]json.RawMessage) {
	var m struct {
		Worker map[string]json.RawMessage `json:"worker"`
	}
	h.f.do(http.MethodGet, "/v1/members/"+member, h.owner, nil).decode(h.f.t, &m)
	_ = json.Unmarshal(m.Worker["state"], &state)
	_ = json.Unmarshal(m.Worker["sub_state"], &sub)
	return state, sub, m.Worker
}

// batchLines are the connector trace's read and landing records of one worker.
func (h *managedRealHost) batchLines(member string) []string {
	raw, _ := os.ReadFile(filepath.Join(h.f.teamup(), "logs", "connectors", member+".trace"))
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "bat_") {
			out = append(out, line)
		}
	}
	return out
}

// seenBy reports whether the member has seen the message.
func (h *managedRealHost) seenBy(messageID, member string) bool {
	res := h.f.do(http.MethodGet, "/v1/messages/"+messageID, h.owner, nil)
	var doc struct {
		ReadState []struct {
			MemberID string  `json:"member_id"`
			SeenAt   *string `json:"seen_at"`
		} `json:"read_state"`
		Message struct {
			ReadState []struct {
				MemberID string  `json:"member_id"`
				SeenAt   *string `json:"seen_at"`
			} `json:"read_state"`
		} `json:"message"`
	}
	if res.Status != http.StatusOK || json.Unmarshal(res.Body, &doc) != nil {
		return false
	}
	for _, s := range append(doc.ReadState, doc.Message.ReadState...) {
		if s.MemberID == member && s.SeenAt != nil {
			return true
		}
	}
	return false
}

// A stopped worker is refused by its host, which owns that state: the room
// relays the read, and the host's own text comes back.
func TestConversationInputManagedClaudeStopped(t *testing.T) {
	h := newManagedRealHost(t)
	c := h.create("stopped-claude", "sonnet", "medium")
	if cmd := h.waitCommand(c.MemberID, c.Command.CommandID, 40*time.Second); cmd.State != "done" {
		t.Fatalf("the create ends done: %+v", cmd)
	}
	h.waitState(c.MemberID, "running", 30*time.Second)
	res := h.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", h.owner, map[string]any{"kind": "stop", "args": map[string]any{}, "idempotency_key": "ci-stop"})
	var admitted managedCommand
	res.decode(t, &admitted)
	if got := h.waitCommand(c.MemberID, admitted.CommandID, 40*time.Second); got.State != "done" {
		t.Fatalf("stop ends done: %+v", got)
	}
	h.waitState(c.MemberID, "stopped", 30*time.Second)
	const notRunning = "stopped-claude isn't running. Start it to send it a message."
	room := &managedRoom{f: h.f, owner: h.owner}
	send := room.ciRequest(http.MethodPost, ciSendPath(c.MemberID), "stopped-1", map[string]any{"text": "hi"})
	if send.err != nil {
		t.Fatal(send.err)
	}
	expectRefusal(t, "send to a stopped worker", send.res, http.StatusUnprocessableEntity, "worker_refused", notRunning)
	list := room.ciRequest(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	if list.err != nil {
		t.Fatal(list.err)
	}
	expectRefusal(t, "commands of a stopped worker", list.res, http.StatusUnprocessableEntity, "worker_refused", notRunning)
}
