//go:build acceptance && workerhost

package followup

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	_ "modernc.org/sqlite"
)

// Typing into a managed worker's conversation: the room's two routes and
// their relay to the worker's host. The fake host answers as the app's host
// would; no app runs and no model is called.
//
// Run: go test -tags 'acceptance workerhost' -count=1 -timeout 30m -run '^TestConversationInput' -v ./acceptance/followup

type ciReply struct {
	res apiResult
	err error
}

// ciRequest sends one request as the operator with an exact Idempotency-Key
// (none when key is empty) and waits up to 30 s, so a room's 10 s wait ends
// first. It is safe to call from a goroutine.
func (r *managedRoom) ciRequest(method, path, key string, body any) ciReply {
	socket := r.f.socket()
	if socket == "" {
		return ciReply{err: fmt.Errorf("no running room")}
	}
	transport := r.f.transport(socket)
	defer transport.CloseIdleConnections()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	if err != nil {
		return ciReply{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "TeamupSession "+r.owner)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return ciReply{err: err}
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	return ciReply{res: apiResult{Status: response.StatusCode, Body: out}, err: err}
}

// ciAsync starts a request and returns the channel its answer arrives on.
func (r *managedRoom) ciAsync(method, path, key string, body any) <-chan ciReply {
	out := make(chan ciReply, 1)
	go func() { out <- r.ciRequest(method, path, key, body) }()
	return out
}

func (r *managedRoom) ciWait(t *testing.T, what string, ch <-chan ciReply) apiResult {
	t.Helper()
	select {
	case got := <-ch:
		if got.err != nil {
			t.Fatalf("%s: %v", what, got.err)
		}
		return got.res
	case <-time.After(40 * time.Second):
		t.Fatalf("%s: no answer in 40 s", what)
		return apiResult{}
	}
}

func ciSendPath(member string) string     { return "/v1/workers/" + member + "/conversation:send" }
func ciCommandsPath(member string) string { return "/v1/workers/" + member + "/app-commands" }

type ciRead struct {
	ReadID   string `json:"read_id"`
	MemberID string `json:"member_id"`
	Op       string `json:"op"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Text     string `json:"text"`
	SendKey  string `json:"send_key"`
}

// ciPoll is the host's poll of the conversation long poll, repeated until it
// carries the wanted number of reads.
func (r *managedRoom) ciPoll(t *testing.T, want int) []ciRead {
	t.Helper()
	var reads []ciRead
	r.f.waitFor(30*time.Second, func() bool {
		rep := r.host.call(http.MethodGet, "/v1/hosts/self/conversation-reads", nil)
		if rep.Status != http.StatusOK {
			t.Fatalf("host poll = %d %s, want 200", rep.Status, rep.Body)
		}
		var page struct {
			Reads []ciRead `json:"reads"`
		}
		if err := json.Unmarshal([]byte(rep.Body), &page); err != nil {
			t.Fatalf("host poll body: %v\n%s", err, rep.Body)
		}
		reads = append(reads, page.Reads...)
		return len(reads) >= want
	}, fmt.Sprintf("%d conversation reads on the host's poll", want))
	if len(reads) != want {
		t.Fatalf("host poll carried %d reads, want %d: %+v", len(reads), want, reads)
	}
	return reads
}

func (r *managedRoom) ciAnswer(t *testing.T, read ciRead, body any) hostReply {
	t.Helper()
	return r.host.call(http.MethodPost, "/v1/hosts/self/conversation-reads/"+read.ReadID, body)
}

// ciWaiting fails the test when a caller has already been answered: before the
// host answers, a relayed request is still waiting.
func ciWaiting(t *testing.T, what string, chans ...<-chan ciReply) {
	t.Helper()
	for i, ch := range chans {
		select {
		case got := <-ch:
			t.Fatalf("%s %d was answered before the host did: %+v %s", what, i+1, got.err, got.res.Body)
		default:
		}
	}
}

// ciRunning is a created worker the host has reported running.
func (r *managedRoom) ciRunning(t *testing.T, name string) managedCreated {
	t.Helper()
	c := r.create(name)
	r.completeCreate(c)
	r.reportRunning(r.host, c.MemberID)
	return c
}

func (r *managedRoom) ciDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(r.f.teamup(), "data/room.sqlite3"), RawQuery: "mode=ro&_pragma=busy_timeout(10000)"}).String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func ciCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ciErrorBody(t *testing.T, res apiResult) (code, message string, details map[string]any) {
	t.Helper()
	var e struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.Body, &e); err != nil {
		t.Fatalf("not an error body (%d): %s", res.Status, res.Body)
	}
	return e.Error.Code, e.Error.Message, e.Error.Details
}

// Refusals come in a fixed order, for both routes.
func TestConversationInputRefusals(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("typing-worker")
	r.completeCreate(c)
	send := func(key, text string) apiResult {
		got := r.ciRequest(http.MethodPost, ciSendPath(c.MemberID), key, map[string]any{"text": text})
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.res
	}
	list := func(member string) apiResult {
		got := r.ciRequest(http.MethodGet, ciCommandsPath(member), "", nil)
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.res
	}

	// The caller must be the operator: an agent session is refused first.
	r.f.enroll("conversation-input-agent", "Conversation Input Agent")
	agent := r.f.connect("conversation-input-agent", "Conversation Input Agent", nil).Handle
	if agent == "" {
		t.Fatalf("fixture precondition: the agent's session")
	}
	const forbidden = "Only the room operator can message a worker directly."
	expectRefusal(t, "agent lists commands", r.f.do(http.MethodGet, ciCommandsPath(c.MemberID), agent, nil), http.StatusForbidden, "forbidden", forbidden)
	expectRefusal(t, "agent sends", r.f.do(http.MethodPost, ciSendPath(c.MemberID), agent, map[string]any{"text": "hi"}), http.StatusForbidden, "forbidden", forbidden)

	// No such worker.
	unknown, err := identity.Generate("mem")
	if err != nil {
		t.Fatal(err)
	}
	expectRefusal(t, "commands for an unknown worker", list(unknown), http.StatusNotFound, "not_found", "No such worker.")
	got := r.ciRequest(http.MethodPost, ciSendPath(unknown), "unknown-1", map[string]any{"text": "hi"})
	expectRefusal(t, "send to an unknown worker", got.res, http.StatusNotFound, "not_found", "No such worker.")

	// Input checks come before the worker's state: this worker isn't running yet.
	expectRefusal(t, "send without a key", send("", "hi"), http.StatusBadRequest, "input_invalid", "")
	expectRefusal(t, "send with empty text", send("empty-1", ""), http.StatusBadRequest, "input_invalid", "")
	over := send("over-1", strings.Repeat("x", 16385))
	code, _, details := ciErrorBody(t, over)
	if over.Status != http.StatusBadRequest || code != "invalid_request" || details["setting"] != "max_message_bytes" ||
		details["limit"] != float64(16384) || details["size"] != float64(16385) {
		t.Errorf("one byte over max_message_bytes: want 400 invalid_request with setting, limit 16384, size 16385; got %d %s", over.Status, over.Body)
	}
	if exact := send("exact-1", strings.Repeat("x", 16384)); exact.Status == http.StatusBadRequest {
		t.Errorf("text of exactly max_message_bytes is not too large: %d %s", exact.Status, exact.Body)
	}

	// The worker isn't running.
	const notRunning = "typing-worker isn't running. Start it to send it a message."
	expectRefusal(t, "send to a worker that isn't running", send("idle-1", "hi"), http.StatusConflict, "worker_not_running", notRunning)
	expectRefusal(t, "commands of a worker that isn't running", list(c.MemberID), http.StatusConflict, "worker_not_running", notRunning)

	// A running worker whose host has gone: host_not_connected.
	r.reportRunning(r.host, c.MemberID)
	r.f.must("plugin", "disable", r.host.pluginID, "--json")
	r.f.waitFor(actionTimeout, func() bool {
		return !strings.Contains(string(r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).Body), r.host.serviceID)
	}, "the host to go offline")
	expectRefusal(t, "send with the host offline", send("offline-1", "hi"), http.StatusConflict, "host_not_connected", "")
	expectRefusal(t, "commands with the host offline", list(c.MemberID), http.StatusConflict, "host_not_connected", "")
}

// The relay: shapes, joining, once per key, the host's refusals and no answer.
func TestConversationInputRelay(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.ciRunning(t, "relay-worker")
	db := r.ciDB(t)
	messages := ciCount(t, db, "SELECT count(*) FROM messages")
	events := ciCount(t, db, "SELECT count(*) FROM durable_events")
	channels := ciCount(t, db, "SELECT count(*) FROM channels")

	// The list: one read with op commands, answered once for two identical callers.
	one := r.ciAsync(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	two := r.ciAsync(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	time.Sleep(500 * time.Millisecond)
	ciWaiting(t, "list caller", one, two)
	reads := r.ciPoll(t, 1)
	if reads[0].Op != "commands" || reads[0].MemberID != c.MemberID || reads[0].Text != "" || reads[0].SendKey != "" {
		t.Fatalf("the list's read: want op commands for the worker with no text or key: %+v", reads[0])
	}
	commands := []map[string]any{
		{"name": "usage", "description": "Show usage", "hint": "", "turn": nil},
		{"name": "model", "description": "Pick a model", "hint": "<name>", "turn": false},
	}
	if rep := r.ciAnswer(t, reads[0], map[string]any{"commands": commands}); rep.Status != http.StatusNoContent {
		t.Fatalf("answering the list: %d %s, want 204", rep.Status, rep.Body)
	}
	for i, ch := range []<-chan ciReply{one, two} {
		res := r.ciWait(t, fmt.Sprintf("list caller %d", i+1), ch)
		var got struct {
			Commands []map[string]any `json:"commands"`
		}
		res.decode(t, &got)
		if res.Status != http.StatusOK || !reflect.DeepEqual(got.Commands, commands) {
			t.Errorf("list caller %d: want 200 with the host's commands in its order, got %d %s", i+1, res.Status, res.Body)
		}
	}
	// An empty list is a list.
	empty := r.ciAsync(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	time.Sleep(300 * time.Millisecond)
	ciWaiting(t, "empty list caller", empty)
	reads = r.ciPoll(t, 1)
	r.ciAnswer(t, reads[0], map[string]any{"commands": []any{}})
	if res := r.ciWait(t, "empty list", empty); res.Status != http.StatusOK || strings.ReplaceAll(string(res.Body), " ", "") != `{"commands":[]}` {
		t.Errorf("an empty list answers {\"commands\":[]}: %d %s", res.Status, res.Body)
	}
	// The host's own refusal is carried with its text.
	refused := r.ciAsync(http.MethodGet, ciCommandsPath(c.MemberID), "", nil)
	time.Sleep(300 * time.Millisecond)
	ciWaiting(t, "refused list caller", refused)
	reads = r.ciPoll(t, 1)
	r.ciAnswer(t, reads[0], map[string]any{"error": map[string]any{"code": "worker_refused", "text": "Claude Code is not running."}})
	expectRefusal(t, "the host refuses the list", r.ciWait(t, "refused list", refused), http.StatusUnprocessableEntity, "worker_refused", "Claude Code is not running.")

	// A send: the read carries the text and the caller's key.
	sent := r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), "relay-key-1", map[string]any{"text": "hello there"})
	time.Sleep(300 * time.Millisecond)
	ciWaiting(t, "send caller", sent)
	reads = r.ciPoll(t, 1)
	if reads[0].Op != "send" || reads[0].MemberID != c.MemberID || reads[0].Text != "hello there" || reads[0].SendKey != "relay-key-1" {
		t.Fatalf("the send's read: want op send with the text and the caller's key: %+v", reads[0])
	}
	r.ciAnswer(t, reads[0], map[string]any{"sent": map[string]any{"outcome": "sent", "reply": nil}})
	first := r.ciWait(t, "send", sent)
	if first.Status != http.StatusOK || strings.ReplaceAll(string(first.Body), " ", "") != `{"outcome":"sent","reply":null}` {
		t.Fatalf("a send answers 200 {\"outcome\":\"sent\",\"reply\":null}: %d %s", first.Status, first.Body)
	}
	// The same key and text again: the recorded answer, with no host involved.
	begin := time.Now()
	again := r.ciRequest(http.MethodPost, ciSendPath(c.MemberID), "relay-key-1", map[string]any{"text": "hello there"})
	if again.err != nil || again.res.Status != http.StatusOK || !bytes.Equal(again.res.Body, first.Body) || time.Since(begin) > 5*time.Second {
		t.Errorf("a replay answers the same body at once without the host: %+v after %s", again, time.Since(begin))
	}
	// The same key with other text.
	expectRefusal(t, "same key, other text", r.ciRequest(http.MethodPost, ciSendPath(c.MemberID), "relay-key-1", map[string]any{"text": "other text"}).res,
		http.StatusConflict, "idempotency_conflict", "")

	// A send with the key of a waiting send joins it: one read, two answers.
	a := r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), "relay-key-2", map[string]any{"text": "/status now"})
	b := r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), "relay-key-2", map[string]any{"text": "/status now"})
	time.Sleep(500 * time.Millisecond)
	ciWaiting(t, "joined send caller", a, b)
	reads = r.ciPoll(t, 1)
	r.ciAnswer(t, reads[0], map[string]any{"sent": map[string]any{"outcome": "done", "reply": "Model x · effort low"}})
	for i, ch := range []<-chan ciReply{a, b} {
		res := r.ciWait(t, fmt.Sprintf("joined send %d", i+1), ch)
		var got struct {
			Outcome string  `json:"outcome"`
			Reply   *string `json:"reply"`
		}
		res.decode(t, &got)
		if res.Status != http.StatusOK || got.Outcome != "done" || got.Reply == nil || *got.Reply != "Model x · effort low" {
			t.Errorf("joined send %d: want 200 done with the reply, got %d %s", i+1, res.Status, res.Body)
		}
	}

	// The host refuses a send: 422 with its text, and it is recorded as refused.
	busy := r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), "relay-key-3", map[string]any{"text": "busy text"})
	time.Sleep(300 * time.Millisecond)
	ciWaiting(t, "refused send caller", busy)
	reads = r.ciPoll(t, 1)
	r.ciAnswer(t, reads[0], map[string]any{"error": map[string]any{"code": "worker_refused", "text": "Codex is busy."}})
	expectRefusal(t, "the host refuses a send", r.ciWait(t, "refused send", busy), http.StatusUnprocessableEntity, "worker_refused", "Codex is busy.")

	// Nothing reached messages, events or channels.
	if got := ciCount(t, db, "SELECT count(*) FROM messages"); got != messages {
		t.Errorf("messages %d -> %d: typing writes no message", messages, got)
	}
	if got := ciCount(t, db, "SELECT count(*) FROM durable_events"); got != events {
		t.Errorf("durable events %d -> %d: typing writes no event", events, got)
	}
	if got := ciCount(t, db, "SELECT count(*) FROM channels"); got != channels {
		t.Errorf("channels %d -> %d", channels, got)
	}

	// One activity record per send the host answered; none for a replay, a join or the lists.
	rows, err := db.Query(`SELECT actor_role, target_type, target_id, outcome, summary_json FROM activity_records WHERE action='worker.conversation_send' ORDER BY occurred_at_us, activity_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type activity struct{ role, targetType, target, outcome, summary string }
	var got []activity
	for rows.Next() {
		var a activity
		if err := rows.Scan(&a.role, &a.targetType, &a.target, &a.outcome, &a.summary); err != nil {
			t.Fatal(err)
		}
		got = append(got, a)
	}
	want := []struct {
		outcome string
		bytes   int
		command any
	}{{"sent", len("hello there"), nil}, {"done", len("/status now"), "status"}, {"refused", len("busy text"), nil}}
	if len(got) != len(want) {
		t.Fatalf("activity records: want %d (sent, done, refused), got %d: %+v", len(want), len(got), got)
	}
	for i, w := range want {
		var summary map[string]any
		if err := json.Unmarshal([]byte(got[i].summary), &summary); err != nil {
			t.Fatal(err)
		}
		if got[i].role != "operator" || got[i].target != c.MemberID || got[i].outcome != w.outcome ||
			len(summary) != 2 || summary["bytes"] != float64(w.bytes) || summary["command"] != w.command {
			t.Errorf("activity %d: want operator on the worker, outcome %s, summary {bytes %d, command %v}; got %+v", i, w.outcome, w.bytes, w.command, got[i])
		}
		for _, text := range []string{"hello there", "/status now", "busy text"} {
			if strings.Contains(got[i].summary, text) {
				t.Errorf("activity %d keeps the text %q: %s", i, text, got[i].summary)
			}
		}
	}
}

// No answer in 10 s is 504, a late answer is still recorded and the retry
// with the same key and text gets it; sixteen waiting requests is the bound.
func TestConversationInputNoAnswerAndBound(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.ciRunning(t, "slow-worker")

	late := r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), "late-key-1", map[string]any{"text": "late text"})
	time.Sleep(300 * time.Millisecond)
	ciWaiting(t, "unanswered send caller", late)
	reads := r.ciPoll(t, 1)
	begin := time.Now()
	res := r.ciWait(t, "unanswered send", late)
	if waited := time.Since(begin); waited < 8*time.Second || waited > 12*time.Second {
		t.Errorf("a send nobody answers waits about 10 s, waited %s", waited)
	}
	expectRefusal(t, "no answer", res, http.StatusGatewayTimeout, "host_no_answer", "")
	// The host answers after the caller was told 504; its answer is kept.
	r.ciAnswer(t, reads[0], map[string]any{"sent": map[string]any{"outcome": "sent", "reply": nil}})
	retry := r.ciRequest(http.MethodPost, ciSendPath(c.MemberID), "late-key-1", map[string]any{"text": "late text"})
	if retry.err != nil || retry.res.Status != http.StatusOK || strings.ReplaceAll(string(retry.res.Body), " ", "") != `{"outcome":"sent","reply":null}` {
		t.Errorf("the retry after a late answer gets that answer at once: %+v", retry)
	}

	// Sixteen requests wait; the seventeenth is refused at once.
	var waiting []<-chan ciReply
	for i := 0; i < 16; i++ {
		waiting = append(waiting, r.ciAsync(http.MethodPost, ciSendPath(c.MemberID), fmt.Sprintf("bound-key-%02d", i), map[string]any{"text": fmt.Sprintf("bound %02d", i)}))
	}
	time.Sleep(time.Second)
	ciWaiting(t, "waiting request", waiting...)
	over := r.ciRequest(http.MethodPost, ciSendPath(c.MemberID), "bound-key-17", map[string]any{"text": "one too many"})
	if over.err != nil {
		t.Fatal(over.err)
	}
	expectRefusal(t, "the seventeenth waiting request", over.res, http.StatusTooManyRequests, "too_many_reads", "")
	var group sync.WaitGroup
	for i, ch := range waiting {
		group.Add(1)
		go func(i int, ch <-chan ciReply) {
			defer group.Done()
			if got := <-ch; got.err != nil || got.res.Status != http.StatusGatewayTimeout {
				t.Errorf("waiting request %d ends 504 with nobody answering: %+v", i, got)
			}
		}(i, ch)
	}
	group.Wait()
}
