//go:build linux

package conformance

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type simplifiedFixtureRoom struct {
	harness                 *conformanceHarness
	project                 string
	fixture                 *fixtureProcess
	api                     *externalAPI
	handle, member, channel string
}

func newSimplifiedFixtureRoom(t *testing.T, harness *conformanceHarness, name string) *simplifiedFixtureRoom {
	t.Helper()
	project := harness.project(t, name)
	config := filepath.Join(project, ".teamup", "config.json")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	value := decodeObject(t, data)
	value["send_wait_timeout_ms"] = 120
	data, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, data, 0600); err != nil {
		t.Fatal(err)
	}
	api := harness.api(t, project)
	api.client.Timeout = 3 * time.Second
	status, operator := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true}, "")
	if status != http.StatusCreated {
		t.Fatalf("operator: %d %#v", status, operator)
	}
	handle := operator["session_handle"].(string)
	status, channels := api.request(http.MethodGet, "/v1/channels", nil, handle)
	if status != http.StatusOK {
		t.Fatalf("channels: %d %#v", status, channels)
	}
	channel := channels["channels"].([]any)[0].(map[string]any)["id"].(string)
	fixture := harness.startFixture(t, project, filepath.Join(harness.root, name+"-effects"))
	attached := fixture.request(map[string]any{"request_id": "attach", "subject": "alpha", "command": "attach", "display_name": "Alpha"})
	return &simplifiedFixtureRoom{harness: harness, project: project, fixture: fixture, api: api, handle: handle,
		member: memberIDFromAttach(t, attached), channel: channel}
}
func (room *simplifiedFixtureRoom) publish(id string) {
	room.fixture.request(map[string]any{"request_id": id, "subject": "alpha", "command": "publish_status", "status": "idle",
		"native_support": map[string]any{"start": true, "queue": true, "steer": true, "interrupt": true}})
}
func (room *simplifiedFixtureRoom) gate(id, name, delivery string) {
	value := map[string]any{"request_id": id, "subject": "alpha", "command": "pause", "gate": name}
	if delivery != "" {
		value["delivery_id"] = delivery
	}
	room.fixture.request(value)
}
func (room *simplifiedFixtureRoom) release(id, name, delivery string) {
	value := map[string]any{"request_id": id, "subject": "alpha", "command": "release", "gate": name}
	if delivery != "" {
		value["delivery_id"] = delivery
	}
	room.fixture.request(value)
}
func (room *simplifiedFixtureRoom) send(key, text string) map[string]any {
	status, response := room.api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{"channel_id": room.channel,
		"recipient_member_ids": []string{room.member}, "priority": "normal", "content": map[string]any{"format": "text/plain", "text": text}},
		room.handle, map[string]string{"Idempotency-Key": key})
	if status != http.StatusCreated && status != http.StatusOK {
		room.api.t.Fatalf("send: %d %#v", status, response)
	}
	return response
}
func simplifiedResult(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	values, ok := response["recipient_results"].([]any)
	if !ok || len(values) != 1 {
		t.Fatalf("send recipient results: %#v", response)
	}
	return values[0].(map[string]any)
}
func (room *simplifiedFixtureRoom) delivery(id, state string) map[string]any {
	room.api.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, value := room.api.request(http.MethodGet, "/v1/deliveries/"+id, nil, room.handle)
		if status != http.StatusOK {
			room.api.t.Fatalf("delivery: %d %#v", status, value)
		}
		if value["state"] == state {
			return value
		}
		time.Sleep(10 * time.Millisecond)
	}
	room.api.t.Fatalf("delivery %s did not become %s", id, state)
	return nil
}
func (room *simplifiedFixtureRoom) records() []any {
	return ledgerRecords(room.api.t, room.fixture, "alpha")
}
func (room *simplifiedFixtureRoom) nativeMessages(inputID string) []any {
	var messages []any
	after := 0
	for {
		response := room.fixture.request(map[string]any{"request_id": fmt.Sprintf("native-page-%d", after), "subject": "alpha",
			"command": "ledger_messages", "input_id": inputID, "after_index": after, "limit": 2})
		value := decodeObject(room.api.t, response.Result)
		messages = append(messages, value["messages"].([]any)...)
		if value["next_after_index"] == nil {
			return messages
		}
		index, err := value["next_after_index"].(json.Number).Int64()
		if err != nil || int(index) <= after {
			room.api.t.Fatalf("invalid native observation page: %#v", value)
		}
		after = int(index)
	}
}
func (room *simplifiedFixtureRoom) waitFinished() map[string]any {
	t := room.api.t
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		room.fixture.mu.Lock()
		for i, event := range room.fixture.events {
			if event.Event == "input_finished" {
				room.fixture.events = append(room.fixture.events[:i], room.fixture.events[i+1:]...)
				room.fixture.mu.Unlock()
				return decodeObject(t, event.Result)
			}
		}
		room.fixture.mu.Unlock()
		select {
		case <-room.fixture.wake:
		case <-deadline.C:
			t.Fatal("input finish observation timed out")
		}
	}
}
func (room *simplifiedFixtureRoom) offline() {
	room.fixture.request(map[string]any{"request_id": "close", "subject": "alpha", "command": "close"})
}
func (room *simplifiedFixtureRoom) reconnect() {
	room.fixture.request(map[string]any{"request_id": "reattach", "subject": "alpha", "command": "reconnect", "display_name": "Alpha"})
}
func (room *simplifiedFixtureRoom) fence(action string, revision any, token string) map[string]any {
	t := room.api.t
	t.Helper()
	status, result := room.api.request(http.MethodPost, "/v1/members/"+room.member+":"+action,
		map[string]any{"expected_revision": revision, "operation_token": token}, room.handle)
	if status != http.StatusOK {
		t.Fatalf("fence %s: %d %#v", action, status, result)
	}
	return result["fence"].(map[string]any)
}
func (room *simplifiedFixtureRoom) currentFence() map[string]any {
	status, result := room.api.request(http.MethodGet, "/v1/members/"+room.member+"/delivery-fence", nil, room.handle)
	if status != http.StatusOK {
		room.api.t.Fatalf("get fence: %d %#v", status, result)
	}
	return result["fence"].(map[string]any)
}

func TestSimplifiedMessagingExternalOrderedCuts(t *testing.T) {
	if testing.Short() {
		t.Skip("external public connector fixture")
	}
	harness := newConformanceHarness(t)
	t.Run("deadline before start retains backlog", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-unstarted")
		room.gate("hold-start", "before_start", "")
		room.publish("ready")
		sent := room.send("unstarted", "retained before start")
		result := simplifiedResult(t, sent)
		id := result["delivery_id"].(string)
		room.fixture.waitGate("hold-start", "alpha", "before_start", id)
		if result["disposition"] != "queued" || result["queue_location"] != "teamup" {
			t.Fatalf("unstarted deadline: %#v", result)
		}
		room.delivery(id, "pending")
		if records := room.records(); len(records) != 0 {
			t.Fatalf("native effect before start: %#v", records)
		}
		room.release("allow-backlog", "before_start", "")
		room.delivery(id, "succeeded")
		finished := room.waitFinished()
		if finished["input"].(map[string]any)["kind"] != "backlog" {
			t.Fatalf("unstarted timeout bypassed retained backlog: %#v", finished)
		}
	})
	t.Run("deadline then late receipt and lost replies", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-late")
		room.gate("hold-finish", "before_finish", "")
		room.fixture.request(map[string]any{"request_id": "lose-replies", "subject": "alpha", "command": "set_native",
			"start_mode": "drop_response_retry", "finish_mode": "drop_response_retry"})
		room.publish("ready")
		sent := room.send("late", "late acceptance")
		result := simplifiedResult(t, sent)
		id := result["delivery_id"].(string)
		room.fixture.waitGate("hold-finish", "alpha", "before_finish", id)
		if result["disposition"] != "awaiting_receipt" {
			t.Fatalf("deadline result: %#v", result)
		}
		room.delivery(id, "executing")
		room.release("release-finish", "before_finish", "")
		room.delivery(id, "succeeded")
		finished := room.waitFinished()
		if finished["idempotency_replayed"] != true {
			t.Fatalf("lost finish response did not replay: %#v", finished)
		}
		replayed := room.send("late", "late acceptance")
		if replayed["idempotency_replayed"] != true || simplifiedResult(t, replayed)["disposition"] != "accepted" {
			t.Fatalf("late send replay: %#v", replayed)
		}
		records := room.records()
		if len(records) != 1 || len(records[0].(map[string]any)["delivery_ids"].([]any)) != 1 {
			t.Fatalf("duplicate native input: %#v", records)
		}
	})
	t.Run("backlog pages exclude later arrival", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-pages")
		room.offline()
		var ids []string
		var originals []any
		for i := 0; i < 5; i++ {
			sent := room.send(fmt.Sprintf("old-%d", i), fmt.Sprintf("original-%d", i))
			ids = append(ids, simplifiedResult(t, sent)["delivery_id"].(string))
			originals = append(originals, sent["message"])
		}
		room.reconnect()
		room.gate("all-pages", "after_all_pages", "")
		room.gate("hold-next", "before_start", "")
		room.publish("ready")
		room.fixture.waitGate("hold-next", "alpha", "before_start", ids[0])
		room.release("start-snapshot", "before_start", "")
		room.fixture.waitGate("all-pages", "alpha", "after_all_pages", ids[0])
		if records := room.records(); len(records) != 0 {
			t.Fatalf("native submission preceded complete pages: %#v", records)
		}
		later := room.send("later", "later arrival")
		laterID := simplifiedResult(t, later)["delivery_id"].(string)
		room.gate("hold-later", "before_start", laterID)
		room.release("submit-snapshot", "after_all_pages", "")
		room.waitFinished()
		room.fixture.waitGate("hold-later", "alpha", "before_start", laterID)
		records := room.records()
		if len(records) != 1 {
			t.Fatalf("native batch count: %#v", records)
		}
		record := records[0].(map[string]any)
		recordIDs := record["delivery_ids"].([]any)
		if len(recordIDs) != len(ids) {
			t.Fatalf("incomplete snapshot: %#v", record)
		}
		messages := room.nativeMessages(record["input_id"].(string))
		for i, id := range ids {
			if recordIDs[i] != id || !reflect.DeepEqual(messages[i].(map[string]any)["message"], originals[i]) {
				t.Fatalf("original envelope/order changed at %d: %#v", i, messages[i])
			}
			room.delivery(id, "succeeded")
		}
		room.delivery(laterID, "pending")
		room.release("allow-later", "before_start", laterID)
		room.delivery(laterID, "succeeded")
	})
	t.Run("old handback replay cannot touch newer input", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-handback")
		room.fixture.request(map[string]any{"request_id": "defer", "subject": "alpha", "command": "set_native", "native_outcome": "deferred"})
		room.publish("ready")
		sent := room.send("handback", "deferred original")
		id := simplifiedResult(t, sent)["delivery_id"].(string)
		old := room.waitFinished()
		oldInput := old["input"].(map[string]any)
		room.delivery(id, "pending")
		room.gate("new-start", "after_start_commit", id)
		room.fixture.request(map[string]any{"request_id": "succeed", "subject": "alpha", "command": "set_native", "native_outcome": "succeeded"})
		room.publish("new-ready")
		room.fixture.waitGate("new-start", "alpha", "after_start_commit", id)
		replay := room.fixture.request(map[string]any{"request_id": "old-finish", "subject": "alpha", "command": "replay_finish", "input_id": oldInput["id"]})
		value := decodeObject(t, replay.Result)
		if value["idempotency_replayed"] != true || !reflect.DeepEqual(value["input"], oldInput) {
			t.Fatalf("old immutable receipt changed: %#v", value)
		}
		room.delivery(id, "executing")
		room.release("new-effect", "after_start_commit", id)
		room.delivery(id, "succeeded")
		if records := room.records(); len(records) != 1 {
			t.Fatalf("handback caused duplicate effect: %#v", records)
		}
	})
	t.Run("pause resume supersedes old no-effect handback", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-pause")
		room.fixture.request(map[string]any{"request_id": "defer", "subject": "alpha", "command": "set_native", "native_outcome": "deferred", "finish_mode": "drop_response_retry"})
		room.gate("hold-old", "before_finish", "")
		room.publish("ready")
		old := room.send("old", "old no-effect")
		oldID := simplifiedResult(t, old)["delivery_id"].(string)
		room.fixture.waitGate("hold-old", "alpha", "before_finish", oldID)
		fence := room.currentFence()
		paused := room.fence("fence-deliveries", fence["revision"], "pause-cut")
		later := room.send("new", "new after pause")
		laterID := simplifiedResult(t, later)["delivery_id"].(string)
		room.fence("release-deliveries", paused["revision"], "pause-cut")
		room.gate("hold-new", "before_start", laterID)
		room.fixture.request(map[string]any{"request_id": "succeed", "subject": "alpha", "command": "set_native", "native_outcome": "succeeded"})
		room.release("finish-old", "before_finish", "")
		finished := room.waitFinished()
		if finished["idempotency_replayed"] != true || finished["input"].(map[string]any)["receipt"].(map[string]any)["outcome"] != "failed" {
			t.Fatalf("lost transformed handback replay: %#v", finished)
		}
		failed := room.delivery(oldID, "failed")
		if failed["reason"] == nil {
			t.Fatalf("superseded handback omitted reason: %#v", failed)
		}
		room.delivery(laterID, "pending")
		if records := room.records(); len(records) != 0 {
			t.Fatalf("no-effect handback recorded native effect: %#v", records)
		}
		room.fixture.waitGate("hold-new", "alpha", "before_start", laterID)
		room.release("allow-new", "before_start", laterID)
		room.delivery(laterID, "succeeded")
	})
	t.Run("clear replay preserves subsequent arrivals", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-clear")
		room.offline()
		old := room.send("old", "old pending")
		oldID := simplifiedResult(t, old)["delivery_id"].(string)
		path := "/v1/members/" + room.member + "/queue:clear"
		status, cleared := room.api.requestHeaders(http.MethodPost, path, map[string]any{}, room.handle, map[string]string{"Idempotency-Key": "clear-cut"})
		if status != http.StatusOK {
			t.Fatalf("queue clear: %d %#v", status, cleared)
		}
		later := room.send("later", "new pending")
		laterID := simplifiedResult(t, later)["delivery_id"].(string)
		status, replay := room.api.requestHeaders(http.MethodPost, path, map[string]any{}, room.handle, map[string]string{"Idempotency-Key": "clear-cut"})
		if status != http.StatusOK || replay["idempotency_replayed"] != true ||
			!reflect.DeepEqual(replay["cancelled_delivery_ids"], cleared["cancelled_delivery_ids"]) {
			t.Fatalf("clear replay: %d %#v", status, replay)
		}
		room.delivery(oldID, "cancelled")
		room.delivery(laterID, "pending")
	})
	t.Run("clear excludes executing input", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-clear-executing")
		room.gate("hold-input", "after_start_commit", "")
		room.publish("ready")
		sent := room.send("executing", "native ownership already admitted")
		id := simplifiedResult(t, sent)["delivery_id"].(string)
		room.fixture.waitGate("hold-input", "alpha", "after_start_commit", id)
		later := room.send("pending", "pending behind current input")
		laterID := simplifiedResult(t, later)["delivery_id"].(string)
		status, cleared := room.api.requestHeaders(http.MethodPost, "/v1/members/"+room.member+"/queue:clear", map[string]any{}, room.handle, map[string]string{"Idempotency-Key": "clear-executing"})
		if status != http.StatusOK || cleared["excluded_executing_count"] != json.Number("1") || cleared["cancelled_count"] != json.Number("1") {
			t.Fatalf("clear/start result: %d %#v", status, cleared)
		}
		room.delivery(id, "executing")
		room.delivery(laterID, "cancelled")
		room.release("finish-owned", "after_start_commit", "")
		room.delivery(id, "succeeded")
		if records := room.records(); len(records) != 1 {
			t.Fatalf("clear retracted or duplicated native ownership: %#v", records)
		}
	})
}
