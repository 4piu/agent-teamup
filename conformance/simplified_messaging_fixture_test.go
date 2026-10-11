//go:build linux

package conformance

import (
	"net/http"
	"path/filepath"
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
func (room *simplifiedFixtureRoom) send(key, text string) map[string]any {
	status, response := room.api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{"channel_id": room.channel,
		"recipient_member_ids": []string{room.member}, "priority": "normal", "content": map[string]any{"format": "text/plain", "text": text}},
		room.handle, map[string]string{"Idempotency-Key": key})
	if status != http.StatusCreated && status != http.StatusOK {
		room.api.t.Fatalf("send: %d %#v", status, response)
	}
	return response
}

// simplifiedResult reads the delivery-era recipient result. It is retained
// only for bridge_fixture_test.go (owned elsewhere); mailbox sends carry no
// recipient results.
func simplifiedResult(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	values, ok := response["recipient_results"].([]any)
	if !ok || len(values) != 1 {
		t.Fatalf("send recipient results: %#v", response)
	}
	return values[0].(map[string]any)
}
func (room *simplifiedFixtureRoom) message(id string) map[string]any {
	room.api.t.Helper()
	status, value := room.api.request(http.MethodGet, "/v1/messages/"+id, nil, room.handle)
	if status != http.StatusOK {
		room.api.t.Fatalf("message: %d %#v", status, value)
	}
	return value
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

// TestSimplifiedMessagingExternalOrderedCuts maps to diagrams C (paused and
// offline recipients) and J (lost send reply).
//
// Retired delivery-era subtests (the guarantees they pinned no longer exist):
//   - "deadline before start retains backlog": no send wait or backlog input.
//   - "deadline then late receipt and lost replies": no receipts; the lost
//     send reply part is kept below.
//   - "backlog pages exclude later arrival": no input snapshots or pages.
//   - "old handback replay cannot touch newer input": no inputs or handbacks.
//   - "pause resume supersedes old no-effect handback": replaced by the
//     pause subtest; a fence now suppresses wake-ups and cancels nothing.
//   - "clear replay preserves subsequent arrivals", "clear excludes executing
//     input": the queue:clear route is gone.
func TestSimplifiedMessagingExternalOrderedCuts(t *testing.T) {
	if testing.Short() {
		t.Skip("external public connector fixture")
	}
	harness := newConformanceHarness(t)
	t.Run("pause fence gates wakes without cancelling unread mail", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-pause")
		room.publish("ready")
		paused := room.fence("fence-deliveries", room.currentFence()["revision"], "pause-cut")
		first := stringField(t, admittedMessage(t, room.send("paused-1", "first while paused"), room.member), "id")
		second := stringField(t, admittedMessage(t, room.send("paused-2", "second while paused"), room.member), "id")
		room.fence("release-deliveries", paused["revision"], "pause-cut")
		// The release's reset is the first submission: in stream order, no
		// admission wake-up preceded it while the fence held.
		assertWake(t, waitWakes(t, room.fixture, "alpha", 1)[0], "normal", "reset", "start", 2, 0)
		messages := inboxMessages(t, room.fixture.readInbox("alpha"))
		if len(messages) != 2 || messages[0]["id"] != first || messages[1]["id"] != second ||
			messages[0]["content"].(map[string]any)["text"] != "first while paused" {
			t.Fatalf("inbox after release=%#v", messages)
		}
		for _, id := range []string{first, second} {
			if state := readState(t, room.message(id), room.member); state["state"] != "unread" {
				t.Fatalf("pause or read changed entry %s: %#v", id, state)
			}
		}
	})
	t.Run("offline recipient keeps unread mail and is woken on reattach", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-offline")
		room.publish("ready")
		room.offline()
		id := stringField(t, admittedMessage(t, room.send("offline-1", "sent while offline"), room.member), "id")
		room.reconnect()
		room.publish("ready-again")
		assertWake(t, waitWakes(t, room.fixture, "alpha", 1)[0], "normal", "reset", "start", 1, 0)
		if ids := inboxIDs(t, room.fixture.readInbox("alpha")); len(ids) != 1 || ids[0] != id {
			t.Fatalf("inbox after reattach=%v", ids)
		}
	})
	t.Run("lost send reply replays the same message exactly", func(t *testing.T) {
		room := newSimplifiedFixtureRoom(t, harness, "simplified-lost-send")
		room.publish("ready")
		status, human := room.api.request(http.MethodGet, "/v1/snapshot", nil, room.handle)
		caller, _ := human["caller"].(map[string]any)
		humanID, _ := caller["member_id"].(string)
		if status != http.StatusOK || humanID == "" {
			t.Fatalf("attached human: %d %#v", status, human)
		}
		send := map[string]any{"channel_id": room.channel, "recipient_member_id": humanID, "text": "lost reply", "idempotency_key": "lost-send"}
		lost := decodeObject(t, room.fixture.do("alpha", "send_message", mergeFields(send, map[string]any{"lose_response": true})).Result)
		if lost["response_lost"] != true {
			t.Fatalf("lost send=%#v", lost)
		}
		replay := decodeObject(t, room.fixture.do("alpha", "send_message", send).Result)
		message, _ := replay["message"].(map[string]any)
		id, _ := message["id"].(string)
		if replay["idempotency_replayed"] != true || id == "" || readState(t, message, humanID)["state"] != "unread" {
			t.Fatalf("replayed send=%#v", replay)
		}
		status, page := room.api.request(http.MethodGet, "/v1/messages?sender_member_id="+room.member, nil, room.handle)
		if messages, _ := page["messages"].([]any); status != http.StatusOK || len(messages) != 1 || messages[0].(map[string]any)["id"] != id {
			t.Fatalf("sender history after replay=%d %#v", status, page)
		}
		status, inbox := room.api.request(http.MethodGet, "/v1/members/"+humanID+"/inbox", nil, room.handle)
		if ids := inboxIDs(t, inbox); status != http.StatusOK || len(ids) != 1 || ids[0] != id {
			t.Fatalf("human inbox after replay=%d %#v", status, inbox)
		}
	})
}

func mergeFields(base, extra map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(extra))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range extra {
		merged[key] = value
	}
	return merged
}
