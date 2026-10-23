//go:build acceptance

package at185

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Public OpenAPI request syntax only. All data is admitted through the real
// server; there is no direct store write or synthetic message/notice fixture.
func (r *room) wire(method, path, contentType, handle, key string, body io.Reader) (int, []byte) {
	r.t.Helper()
	_, socket := r.status()
	return r.wireSocket(socket, method, path, contentType, handle, key, body)
}

func (r *room) wireSocket(socket, method, path, contentType, handle, key string, body io.Reader) (int, []byte) {
	r.t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequest(method, "http://teamup.local"+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request.Header.Set("Authorization", "TeamupSession "+handle)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, data
}

func TestMentionExpansionKeepsOrdinaryExcerptCompleteness(t *testing.T) {
	r := newRoomWithSettings(t, map[string]any{"wake_inbox_bytes": 32768, "max_tool_result_bytes": 65536, "excerpt_bytes": 64})
	var roster struct{ Members []struct{ ID, Kind string } }
	decode(t, r.must("chat", "members", "--json"), &roster)
	owner := ""
	for _, member := range roster.Members {
		if member.Kind == "human" {
			owner = member.ID
			break
		}
	}
	if owner == "" {
		t.Fatal("FIXTURE: scratch human owner missing")
	}
	handle := r.operator()
	revision := r.api("GET", "/v1/members/"+owner, nil, handle)["revision"]
	name := "AT185_EXPANDED_MENTION_" + strings.Repeat("m", 90)
	r.api("PATCH", "/v1/members/"+owner, map[string]any{"expected_revision": revision, "display_name": name}, handle)
	h := r.join("18500025-0000-4000-8000-000000000025", true)
	const body = "@x café task"
	payload := map[string]any{"channel_id": r.channel(), "recipient_member_ids": []string{h.member}, "content": map[string]any{"format": "text/plain", "text": body}, "priority": "urgent", "mentions": []any{map[string]any{"start": 0, "length": 2, "kind": "member", "id": owner}}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	status, out := r.wire("POST", "/v1/messages", "application/json", handle, "at185-mentioned-excerpt", bytes.NewReader(data))
	if status != 201 {
		t.Fatalf("mention admission: %d %s", status, out)
	}
	var sent struct{ Message struct{ ID string } }
	decode(t, string(out), &sent)
	if sent.Message.ID == "" {
		t.Fatal("FIXTURE: admitted mention has no ID")
	}
	hintOnly(t, h.wake(), "café task")
	stillUnread(t, r, h, sent.Message.ID)
	page := h.inbox()
	containsAll(t, page, sent.Message.ID)
	if !regexp.MustCompile(`"complete"\s*:\s*false`).MatchString(page) {
		t.Fatalf("short annotated source was not excerpted after mention expansion: %s", page)
	}
	h.ack(sent.Message.ID)
}

func TestFilesRemainUsableAndRemovedFilesAreExplicit(t *testing.T) {
	for _, text := range []string{"", "AT185 complete text with attached task"} {
		name := "attachment-only"
		if text != "" {
			name = "text-and-file"
		}
		t.Run(name, func(t *testing.T) {
			r := newRoom(t)
			h := r.join("18500026-0000-4000-8000-000000000026", true)
			handle := r.operator()
			const fileName = "AT185-task.txt"
			fileBytes := []byte("AT185 complete attached task café\n")
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			header := textproto.MIMEHeader{}
			header.Set("Content-Disposition", `form-data; name="message"`)
			header.Set("Content-Type", "application/json")
			message, err := writer.CreatePart(header)
			if err != nil {
				t.Fatal(err)
			}
			payload := map[string]any{"channel_id": r.channel(), "recipient_member_ids": []string{h.member}, "content": map[string]any{"format": "text/plain", "text": text}, "priority": "urgent"}
			if err := json.NewEncoder(message).Encode(payload); err != nil {
				t.Fatal(err)
			}
			file, err := writer.CreateFormFile("file", fileName)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write(fileBytes); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			status, out := r.wire("POST", "/v1/messages", writer.FormDataContentType(), handle, "at185-file-admission", &body)
			if status != 201 {
				t.Fatalf("file admission: %d %s", status, out)
			}
			var sent struct {
				Message struct {
					ID          string
					Attachments []struct{ ID string }
				}
			}
			decode(t, string(out), &sent)
			if sent.Message.ID == "" || len(sent.Message.Attachments) != 1 || sent.Message.Attachments[0].ID == "" {
				t.Fatalf("FIXTURE: file admission identity missing: %s", out)
			}
			id, attachment := sent.Message.ID, sent.Message.Attachments[0].ID
			wake := h.wake()
			containsAll(t, wake, id, fileName, attachment)
			if text != "" {
				containsAll(t, wake, text)
			}
			stillUnread(t, r, h, id)
			status, data := r.wire("GET", "/v1/attachments/"+attachment, "", handle, "", nil)
			if status != 200 || !bytes.Equal(data, fileBytes) {
				t.Fatalf("wake-referenced file not usable: status=%d data=%q", status, data)
			}
			r.api("DELETE", "/v1/attachments/"+attachment, nil, handle)
			status, data = r.wire("GET", "/v1/attachments/"+attachment, "", handle, "", nil)
			if status != 410 || !strings.Contains(string(data), "attachment_removed") {
				t.Fatalf("removed file lacked explicit failure: %d %s", status, data)
			}
			const freshBody = "AT185 file removal discovery trigger"
			fresh := r.send(h.member, freshBody, "urgent")
			next := h.wake()
			if strings.Contains(next, freshBody) {
				containsAll(t, next, id, fresh, fileName)
				if !strings.Contains(strings.ToLower(next), "removed") {
					t.Fatalf("full wake silently presents removed file as usable: %s", next)
				}
			} else {
				hintOnly(t, next, freshBody, fileName)
			}
			page := h.inbox()
			containsAll(t, page, id, fileName)
			if !regexp.MustCompile(`"removed"\s*:\s*true`).MatchString(page) {
				t.Fatalf("ordinary inbox lost removal metadata: %s", page)
			}
			h.ack(id, fresh)
		})
	}
}

func TestNoticeOnlyAndMixedInboxKeepActionableNoticeAndExplicitAck(t *testing.T) {
	r := newRoom(t)
	h := r.join("18500027-0000-4000-8000-000000000027", true)
	recipient := r.join("18500028-0000-4000-8000-000000000028", true)
	const body = "AT185_NOTICE original task whose delivery closes"
	reply := h.call("send", map[string]any{"session_id": h.id, "idempotency_key": "at185-notice-source", "channel_id": r.channel(), "recipient_member_ids": []string{recipient.member}, "text": body, "priority": "low"})
	original := regexp.MustCompile(`msg_[0-9a-hjkmnp-tv-z]{26}`).FindString(reply)
	if original == "" {
		t.Fatalf("FIXTURE: sent source ID missing: %s", reply)
	}
	handle := r.operator()
	revision := r.api("GET", "/v1/members/"+recipient.member, nil, handle)["revision"]
	r.api("POST", "/v1/members/"+recipient.member+":dismiss", map[string]any{"expected_revision": revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "at185-notice-dismiss"}, handle)
	wake := h.wake()
	notice := regexp.MustCompile(`ntc_[0-9a-hjkmnp-tv-z]{26}`).FindString(wake)
	if notice == "" {
		t.Fatalf("fitting notice-only wake lacks actionable notice identity: %s", wake)
	}
	containsAll(t, wake, original, "Claude "+recipient.id[:8])
	page := h.inbox()
	containsAll(t, page, notice, original)
	const mixedBody = "AT185_NOTICE ordinary task alongside retained notice"
	mixed := r.send(h.member, mixedBody, "urgent")
	containsAll(t, h.wake(), notice, original, mixed, mixedBody)
	h.ack(notice, mixed)
	remaining := h.inbox()
	if strings.Contains(remaining, notice) {
		t.Fatalf("explicit notice acknowledgement did not remove unread notice: %s", remaining)
	}
	snapshot := r.observeDurable("notice-acknowledged")
	found := false
	for _, row := range snapshot["mailbox_notices"].Rows {
		if row["notice_id"] == notice {
			found = true
			if row["state"] != "acknowledged" {
				t.Fatalf("notice acknowledgement not durable: %+v", row)
			}
		}
	}
	if !found {
		t.Fatal("acknowledged notice disappeared from durable ledger")
	}
}
