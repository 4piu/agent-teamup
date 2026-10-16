package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/testenv"
)

const fakeCodexDirectory = "TEAMUP_FAKE_CODEX_DIRECTORY"

const codexNoUnread = `{"unread_total":0,"unread_priority":0,"unread_notices":0,"senders":[],"priority_ids":[],"more":false}`

func TestMain(m *testing.M) {
	if directory := os.Getenv(fakeCodexDirectory); directory != "" {
		os.Exit(runFakeCodex(directory, os.Args[1:]))
	}
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}

type fakeQueueItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// fakeQueue is the native queue store shared by the fake `codex queue` command
// and the fake app-server, as the real one shares a sqlite file.
type fakeQueue struct{ directory string }

func (queue fakeQueue) path(name string) string { return filepath.Join(queue.directory, name) }

func (queue fakeQueue) items() []fakeQueueItem {
	var items []fakeQueueItem
	if raw, err := os.ReadFile(queue.path("queue.json")); err == nil {
		_ = json.Unmarshal(raw, &items)
	}
	return items
}

func (queue fakeQueue) save(items []fakeQueueItem) {
	raw, _ := json.Marshal(items)
	_ = os.WriteFile(queue.path("queue.json"), raw, 0o600)
}

func (queue fakeQueue) mode() string {
	raw, _ := os.ReadFile(queue.path("mode"))
	return strings.TrimSpace(string(raw))
}

func (queue fakeQueue) record(call string) {
	file, err := os.OpenFile(queue.path("calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		fmt.Fprintln(file, call)
		file.Close()
	}
}

func (queue fakeQueue) calls() []string {
	raw, _ := os.ReadFile(queue.path("calls"))
	return strings.Fields(string(raw))
}

func (queue fakeQueue) count(call string) int {
	total := 0
	for _, seen := range queue.calls() {
		if seen == call {
			total++
		}
	}
	return total
}

func (queue fakeQueue) texts() []string {
	var texts []string
	for _, item := range queue.items() {
		texts = append(texts, item.ID+"="+item.Text)
	}
	return texts
}

func runFakeCodex(directory string, arguments []string) int {
	queue := fakeQueue{directory}
	switch {
	case len(arguments) == 5 && arguments[0] == "queue":
		queue.record("add")
		items := queue.items()
		id := fmt.Sprintf("q%d", len(items)+1+queue.count("add"))
		queue.save(append(items, fakeQueueItem{ID: id, Text: arguments[4]}))
		if queue.mode() == "addlost" {
			return 1
		}
		fmt.Printf("Queued message %s for thread %s.\n", id, arguments[2])
		return 0
	case len(arguments) == 1 && arguments[0] == "app-server":
		queue.record("app-server")
		return runFakeAppServer(queue)
	}
	return 2
}

func runFakeAppServer(queue fakeQueue) int {
	reply := func(id any, result any, failure string) {
		frame := map[string]any{"jsonrpc": "2.0", "id": id}
		if failure != "" {
			frame["error"] = map[string]any{"code": -32600, "message": failure}
		} else {
			frame["result"] = result
		}
		raw, _ := json.Marshal(frame)
		fmt.Println(string(raw))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var request struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Thread string `json:"threadId"`
				ID     string `json:"queuedSubmissionId"`
				Input  []struct {
					Text string `json:"text"`
				} `json:"input"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &request) != nil || request.ID == nil {
			continue
		}
		if request.Method == "initialize" {
			reply(request.ID, map[string]any{}, "")
			continue
		}
		queue.record(strings.TrimPrefix(request.Method, "thread/queue/"))
		mode := queue.mode()
		if mode == "unsupported" {
			reply(request.ID, nil, "Invalid request: unknown variant `"+request.Method+"`")
			continue
		}
		if mode == "listlost" && request.Method == "thread/queue/list" {
			return 1
		}
		if mode == "updatelost" && request.Method == "thread/queue/update" {
			return 1
		}
		items := queue.items()
		index := -1
		for position, item := range items {
			if item.ID == request.Params.ID {
				index = position
			}
		}
		switch request.Method {
		case "thread/queue/list":
			data := []map[string]any{}
			for _, item := range items {
				data = append(data, map[string]any{"id": item.ID, "clientUserMessageId": "c", "input": []map[string]any{{"type": "text", "text": item.Text}}})
			}
			reply(request.ID, map[string]any{"data": data, "nextCursor": nil}, "")
		case "thread/queue/update":
			if index < 0 || mode == "updategone" {
				reply(request.ID, nil, "queued submission not found: "+request.Params.ID)
				continue
			}
			items[index].Text = request.Params.Input[0].Text
			queue.save(items)
			reply(request.ID, map[string]any{"queuedSubmission": map[string]any{"id": items[index].ID, "clientUserMessageId": "c", "input": []any{}}}, "")
		case "thread/queue/delete":
			if mode == "deletefail" {
				reply(request.ID, nil, "queue store is locked")
				continue
			}
			if index >= 0 {
				queue.save(append(items[:index:index], items[index+1:]...))
			}
			reply(request.ID, map[string]any{"deleted": index >= 0}, "")
		default:
			reply(request.ID, nil, "unknown variant `"+request.Method+"`")
		}
	}
	return 0
}

// newQueueRoom returns a BYOC room whose native binary is the fake above.
func newQueueRoom(t *testing.T, directory string) (*localRoom, *roomtest.Wire) {
	t.Helper()
	binary := filepath.Join(directory, "codex")
	script := "#!/bin/sh\n" + fakeCodexDirectory + "='" + directory + "' exec '" + os.Args[0] + "' \"$@\"\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wire := newCodexWire()
	setCodexUnread(wire, codexOneUnread)
	room := testSharedCodexRoom(t, wire, nil)
	room.codexBinary = binary
	return room, wire
}

func oneUnread(count int) string {
	return strings.Replace(codexOneUnread, `"unread_total":1`, fmt.Sprintf(`"unread_total":%d`, count), 1)
}

func TestCodexTwoWakesLeaveOneQueuedItemWithTheLatestLine(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, _ := newQueueRoom(t, directory)
	if outcome := room.queueHint(context.Background(), "first"); outcome.state != "succeeded" || outcome.code != "native_queue_accepted" {
		t.Fatalf("first wake = %+v", outcome)
	}
	if outcome := room.queueHint(context.Background(), "second"); outcome.state != "succeeded" || outcome.code != "native_queue_updated" {
		t.Fatalf("second wake = %+v", outcome)
	}
	if items := queue.items(); len(items) != 1 || items[0].Text != "second" {
		t.Fatalf("queue = %v", queue.texts())
	}
	if queue.count("add") != 1 || queue.count("update") != 1 {
		t.Fatalf("calls = %v", queue.calls())
	}
}

func TestCodexRanItemIsReplacedByANewAdd(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, _ := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")
	queue.save(nil) // the owner ran the item between the wakes
	if outcome := room.queueHint(context.Background(), "second"); outcome.code != "native_queue_accepted" {
		t.Fatalf("second wake = %+v", outcome)
	}
	if queue.count("add") != 2 || queue.count("update") != 0 || len(queue.items()) != 1 || queue.items()[0].Text != "second" {
		t.Fatalf("calls = %v queue = %v", queue.calls(), queue.texts())
	}
}

func TestCodexUnsupportedQueueMethodsFallBackToAddAndAreRemembered(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, _ := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")
	os.WriteFile(queue.path("mode"), []byte("unsupported"), 0o600)
	room.queueHint(context.Background(), "second")
	room.queueHint(context.Background(), "third")
	if queue.count("add") != 3 || queue.count("app-server") != 1 || queue.count("list") != 1 {
		t.Fatalf("calls = %v", queue.calls())
	}
	// A new attached session probes again.
	room.hint.bind(room.hint.generation + 1)
	if room.hint.unsupported || room.hint.id != "" {
		t.Fatalf("a new session kept %q %v", room.hint.id, room.hint.unsupported)
	}
}

func TestCodexZeroUnreadDeletesTheTrackedItem(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, wire := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")

	// A read that leaves mail unread keeps the item.
	setCodexUnread(wire, oneUnread(2))
	room.settleQueuedHint(context.Background())
	if len(queue.items()) != 1 || queue.count("delete") != 0 {
		t.Fatalf("a nonzero read deleted: %v %v", queue.texts(), queue.calls())
	}

	// A failed summary refresh deletes nothing.
	wire.Set("room", "GET", "/v1/members/"+codexFixtureMember+"/inbox/summary", roomtest.Reply{Status: http.StatusInternalServerError, Body: `{}`})
	room.settleQueuedHint(context.Background())
	if len(queue.items()) != 1 || queue.count("delete") != 0 {
		t.Fatalf("a failed refresh deleted: %v %v", queue.texts(), queue.calls())
	}

	// A failed delete keeps the item and the tracking.
	setCodexUnread(wire, codexNoUnread)
	os.WriteFile(queue.path("mode"), []byte("deletefail"), 0o600)
	room.settleQueuedHint(context.Background())
	if len(queue.items()) != 1 || room.hint.id == "" {
		t.Fatalf("a failed delete dropped the item: %v %q", queue.texts(), room.hint.id)
	}

	os.WriteFile(queue.path("mode"), nil, 0o600)
	room.settleQueuedHint(context.Background())
	if len(queue.items()) != 0 || room.hint.id != "" {
		t.Fatalf("zero unread kept the item: %v %q", queue.texts(), room.hint.id)
	}
	// Nothing tracked: no helper is started.
	before := queue.count("app-server")
	room.settleQueuedHint(context.Background())
	if queue.count("app-server") != before {
		t.Fatalf("calls = %v", queue.calls())
	}
}

func TestCodexUncertainUpdateIsNotRepeatedAndAListFailureAdds(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, _ := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")
	os.WriteFile(queue.path("mode"), []byte("updatelost"), 0o600)
	if outcome := room.queueHint(context.Background(), "second"); outcome.state != "outcome_unknown" {
		t.Fatalf("lost update = %+v", outcome)
	}
	if queue.count("update") != 1 || queue.count("add") != 1 {
		t.Fatalf("an uncertain update was repeated or added: %v", queue.calls())
	}
	// The next wake lists first; when the list fails too it adds one new item.
	os.WriteFile(queue.path("mode"), []byte("listlost"), 0o600)
	if outcome := room.queueHint(context.Background(), "third"); outcome.code != "native_queue_accepted" {
		t.Fatalf("after a failed list = %+v", outcome)
	}
	if queue.count("add") != 2 || queue.count("update") != 1 {
		t.Fatalf("calls = %v", queue.calls())
	}
	// An uncertain add leaves nothing tracked, so the next wake adds again.
	queue.save(nil)
	os.WriteFile(queue.path("mode"), []byte("addlost"), 0o600)
	if outcome := room.queueHint(context.Background(), "fourth"); outcome.state != "outcome_unknown" || room.hint.id != "" {
		t.Fatalf("lost add = %+v %q", outcome, room.hint.id)
	}
}

func TestCodexUserQueueItemsAreNeverTouched(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	queue.save([]fakeQueueItem{{ID: "user1", Text: "my own follow-up"}})
	room, wire := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")
	room.queueHint(context.Background(), "second")
	setCodexUnread(wire, codexNoUnread)
	room.settleQueuedHint(context.Background())
	if got := strings.Join(queue.texts(), ","); got != "user1=my own follow-up" {
		t.Fatalf("queue = %v", queue.texts())
	}
}

func TestCodexRestartAdoptsNothing(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	first, _ := newQueueRoom(t, directory)
	first.queueHint(context.Background(), "before restart")
	second, _ := newQueueRoom(t, directory)
	if outcome := second.queueHint(context.Background(), "after restart"); outcome.code != "native_queue_accepted" {
		t.Fatalf("after restart = %+v", outcome)
	}
	if queue.count("update") != 0 || len(queue.items()) != 2 || queue.items()[0].Text != "before restart" {
		t.Fatalf("restart touched the old item: %v %v", queue.texts(), queue.calls())
	}
}

// The owner can run the item between the list and the update.
func TestCodexItemRunBetweenListAndUpdateIsAddedAgain(t *testing.T) {
	directory := t.TempDir()
	queue := fakeQueue{directory}
	room, _ := newQueueRoom(t, directory)
	room.queueHint(context.Background(), "first")
	os.WriteFile(queue.path("mode"), []byte("updategone"), 0o600)
	if outcome := room.queueHint(context.Background(), "second"); outcome.code != "native_queue_accepted" {
		t.Fatalf("second wake = %+v", outcome)
	}
	if queue.count("update") != 1 || queue.count("add") != 2 {
		t.Fatalf("calls = %v", queue.calls())
	}
}
