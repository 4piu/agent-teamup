//go:build linux

package conformance

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestExternalBookmarkOwnershipAndMessageDocuments(t *testing.T) {
	harness := newConformanceHarness(t)
	project := harness.project(t, "bookmarks")
	harness.run(t, project, "start")
	api := harness.api(t, project)
	request := func(method, path, handle string, body any, want int) map[string]any {
		t.Helper()
		status, result := api.request(method, path, body, handle)
		if status != want {
			t.Fatalf("%s %s: %d %#v; want %d", method, path, status, result, want)
		}
		return result
	}
	operator := request(http.MethodPost, "/v1/sessions/operator", "", map[string]any{"attach_human": true, "connector_protocol": 1}, http.StatusCreated)
	handle := operator["session_handle"].(string)
	member := operator["member"].(map[string]any)["id"].(string)
	unattached := api.operator()
	status, agent := api.joinAndBootstrap(map[string]any{
		"adapter_id": "fixture.local", "adapter_version": "1", "subject_namespace": "fixture",
		"subject_value": "bookmark-reader", "display_name": "Bookmark reader",
	})
	if status != http.StatusCreated {
		t.Fatalf("agent bootstrap: %d %#v", status, agent)
	}
	agentHandle := agent["session_handle"].(string)
	agentID := agent["member"].(map[string]any)["id"].(string)
	channels := request(http.MethodGet, "/v1/channels", handle, nil, http.StatusOK)
	channel := channels["channels"].([]any)[0].(map[string]any)["id"].(string)
	send := func(key, sender, recipient string, want int) map[string]any {
		t.Helper()
		status, result := api.requestHeaders(http.MethodPost, "/v1/messages", map[string]any{
			"channel_id": channel, "recipient_member_ids": []string{recipient},
			"content":  map[string]any{"format": "text/plain", "text": "bookmarkneedle " + key},
			"priority": "urgent",
		}, sender, map[string]string{"Idempotency-Key": key})
		if status != want {
			t.Fatalf("send: %d %#v; want %d", status, result, want)
		}
		return result["message"].(map[string]any)
	}
	message := send("bookmark-target", agentHandle, member, http.StatusCreated)
	toAgent := send("agent-target", handle, agentID, http.StatusCreated)
	id := message["id"].(string)
	agentMessageID := toAgent["id"].(string)
	if message["bookmarked"] != false || toAgent["bookmarked"] != false {
		t.Fatalf("admissions omitted false: %#v %#v", message, toAgent)
	}
	base := "/v1/members/" + member + "/bookmarks"
	item := base + "/" + id
	start := request(http.MethodGet, "/v1/snapshot", handle, nil, http.StatusOK)["through_sequence"]
	first := request(http.MethodPut, item, handle, nil, http.StatusOK)
	second := request(http.MethodPut, item, handle, nil, http.StatusOK)
	if first["message_id"] != id || first["bookmarked_at"] == nil || first["bookmarked_at"] != second["bookmarked_at"] {
		t.Fatalf("bookmark receipts: %#v %#v", first, second)
	}

	for _, other := range []string{unattached, agentHandle} {
		request(http.MethodPut, item, other, nil, http.StatusForbidden)
		request(http.MethodDelete, item, other, nil, http.StatusForbidden)
		request(http.MethodGet, base, other, nil, http.StatusForbidden)
	}
	memberPath := "/v1/members/" + member
	agentPath := "/v1/members/" + agentID
	request(http.MethodPut, agentPath+"/bookmarks/"+agentMessageID, agentHandle, nil, http.StatusOK)
	assertMessage := func(document map[string]any, messageID string, marked bool) {
		t.Helper()
		if document["id"] != messageID || document["bookmarked"] != marked {
			t.Fatalf("message %s: bookmarked = %#v, want %t; got %#v", messageID, document["bookmarked"], marked, document)
		}
	}
	assertMessage(request(http.MethodGet, "/v1/messages/"+id, handle, nil, http.StatusOK), id, true)
	assertMessage(request(http.MethodGet, "/v1/messages/"+id, unattached, nil, http.StatusOK), id, false)
	assertMessage(request(http.MethodGet, "/v1/messages/"+id, agentHandle, nil, http.StatusOK), id, false)
	assertMessage(send("agent-target", handle, agentID, http.StatusOK), agentMessageID, false)
	for _, check := range []struct {
		path, handle, id string
	}{
		{"/v1/messages?channel_id=" + channel, handle, id},
		{"/v1/messages?q=bookmarkneedle", handle, id},
		{"/v1/messages:batch-get?message_ids=" + id, handle, id},
		{memberPath + "/inbox", handle, id},
		{agentPath + "/messages", agentHandle, agentMessageID},
		{agentPath + "/inbox", agentHandle, agentMessageID},
	} {
		page := request(http.MethodGet, check.path, check.handle, nil, http.StatusOK)
		var found map[string]any
		for _, row := range page["messages"].([]any) {
			message := row.(map[string]any)
			if message["id"] == check.id {
				found = message
				break
			}
		}
		assertMessage(found, check.id, true)
	}
	list := request(http.MethodGet, base, handle, nil, http.StatusOK)
	rows := list["bookmarks"].([]any)
	if len(rows) != 1 || list["next_before"] != nil {
		t.Fatalf("bookmark page: %#v", list)
	}
	assertMessage(rows[0].(map[string]any)["message"].(map[string]any), id, true)

	request(http.MethodDelete, item, handle, nil, http.StatusNoContent)
	request(http.MethodDelete, item, handle, nil, http.StatusNoContent)
	lastID := send("stream-barrier", handle, agentID, http.StatusCreated)["id"].(string)
	for _, audience := range []struct {
		handle, target, resource string
		want                     int
	}{
		{handle, member, id, 2},
		{unattached, "", "", 0},
		{agentHandle, agentID, agentMessageID, 1},
	} {
		checkBookmarkStream(t, api, audience.handle, start, lastID, audience.target, audience.resource, audience.want)
	}
	request(http.MethodPut, base+"/"+agentMessageID, handle, nil, http.StatusOK)
	assertMessage(send("agent-target", handle, agentID, http.StatusOK), agentMessageID, true)
}

func checkBookmarkStream(t *testing.T, api *externalAPI, handle string, start any, barrier, target, resource string, want int) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://teamup.local/v1/events?after_sequence=%v", start), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "TeamupSession "+handle)
	request.Header.Set("Accept", "text/event-stream")
	response, err := api.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("event stream status: %d", response.StatusCode)
	}
	reader := bufio.NewReader(response.Body)
	got := 0
	for {
		frame := readServiceSSEEvent(t, reader)
		if !strings.Contains(frame, "event: durable.event") {
			continue
		}
		for _, line := range strings.Split(frame, "\n") {
			payload, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(payload), &event); err != nil {
				t.Fatal(err)
			}
			if event["event_type"] == "message.bookmark.updated" {
				if event["target_member_id"] != target || event["resource_type"] != "message" || event["resource_id"] != resource {
					t.Fatalf("unexpected bookmark event: %#v", event)
				}
				got++
			}
			if event["event_type"] == "message.accepted" && event["resource_id"] == barrier {
				if got != want {
					t.Fatalf("bookmark events for %q: got %d, want %d", target, got, want)
				}
				return
			}
		}
	}
}
