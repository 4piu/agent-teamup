package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const (
	mailboxMessageID = "msg_00000000000000000000000000"
	mailboxNoticeID  = "ntc_00000000000000000000000000"
)

func TestMailboxReadUsesForwardQueryWithoutSnapshotOrAcknowledgment(t *testing.T) {
	requests := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.Method != http.MethodGet || request.URL.RequestURI() != "/v1/members/mem_test/inbox?after_sequence=0&limit=10" {
			t.Errorf("mailbox read = %s %s", request.Method, request.URL.RequestURI())
		}
		if request.Header.Get("Authorization") != "TeamupSession ses_test" || request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentUse {
			t.Errorf("mailbox headers = %v", request.Header)
		}
		return responseWith(http.StatusOK, `{"messages":[{"id":"`+mailboxMessageID+`","accepted_sequence":7,"read_state":null}],"notices":[{"id":"`+mailboxNoticeID+`","sequence":8}],"next_after_sequence":8,"has_more":true,"unread_total":11,"unread_priority":2,"unread_notices":3}`), nil
	})})
	page, err := room.Mailbox(context.Background(), connectorchat.MailboxRequest{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if requests != 1 || !page.HasMore || page.NextAfterSequence != 8 || page.UnreadTotal != 11 || page.UnreadPriority != 2 || page.UnreadNotices != 3 {
		t.Fatalf("page = %+v, requests = %d", page, requests)
	}
	if len(page.Messages) != 1 || len(page.Notices) != 1 || page.Messages[0]["read_state"] != nil || page.Messages[0]["accepted_sequence"] != json.Number("7") {
		t.Fatalf("message and notice documents were lost or relabeled: %+v", page)
	}
}

func TestMailboxReadPreservesEmptyPageCursorAndFilter(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.RawQuery != "after_sequence=42&channel_id=chn_selected" {
			t.Errorf("query = %q", request.URL.RawQuery)
		}
		return responseWith(http.StatusOK, `{"messages":[],"notices":[],"has_more":false,"next_after_sequence":42,"unread_total":9,"unread_priority":1,"unread_notices":2}`), nil
	})})
	page, err := room.Mailbox(context.Background(), connectorchat.MailboxRequest{AfterSequence: 42, ChannelID: "chn_selected"})
	if err != nil || page.NextAfterSequence != 42 || page.HasMore || page.UnreadTotal != 9 || page.UnreadNotices != 2 {
		t.Fatalf("empty filtered page = %+v, %v", page, err)
	}
}

func TestMailboxSummaryAndAcknowledgmentAreAlwaysPassive(t *testing.T) {
	var requests []string
	ids := []string{mailboxNoticeID, mailboxMessageID, mailboxNoticeID}
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests = append(requests, request.Method+" "+request.URL.Path)
		if request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive || request.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Errorf("passive request headers = %v", request.Header)
		}
		switch request.URL.Path {
		case "/v1/members/mem_test/inbox/summary":
			return responseWith(http.StatusOK, `{"unread_total":2,"unread_priority":0,"unread_notices":2,"senders":[],"priority_ids":[],"more":false}`), nil
		case "/v1/members/mem_test/inbox:acknowledge":
			var body struct {
				IDs []string `json:"ids"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil || !reflect.DeepEqual(body.IDs, ids) {
				t.Errorf("ack body = %+v, %v", body, err)
			}
			return responseWith(http.StatusOK, `{"items":[{"id":"`+mailboxNoticeID+`","state":"acknowledged","acknowledged_at":"2026-10-10T23:59:01Z"},{"id":"`+mailboxMessageID+`","state":"closed","closed_reason":"channel_deleted"}]}`), nil
		default:
			t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
			return responseWith(http.StatusNotFound, `{}`), nil
		}
	})})
	summary, err := room.MailboxSummary(context.Background())
	if err != nil || summary.UnreadNotices != 2 || len(summary.Senders) != 0 {
		t.Fatalf("summary = %+v, %v", summary, err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		result, err := room.AcknowledgeEntries(context.Background(), ids)
		if err != nil || len(result.Items) != 2 || result.Items[0].ID != mailboxNoticeID || result.Items[0].AcknowledgedAt == nil ||
			result.Items[0].AcknowledgedAt.Format(time.RFC3339) != "2026-10-10T23:59:01Z" || result.Items[1].State != "closed" || result.Items[1].ClosedReason != "channel_deleted" {
			t.Fatalf("ack result = %+v, %v", result, err)
		}
	}
	if len(requests) != 3 || requests[1] != "POST /v1/members/mem_test/inbox:acknowledge" {
		t.Fatalf("summary/ack requests = %v", requests)
	}
}

func TestMailboxReadFollowsPassiveCaller(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Error("passive mailbox read became a use")
		}
		return responseWith(http.StatusOK, `{"messages":[],"notices":[],"next_after_sequence":0}`), nil
	})})
	if _, err := room.Mailbox(connectorchat.Passive(context.Background()), connectorchat.MailboxRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestMailboxPassiveFailuresNeverReattachInline(t *testing.T) {
	for _, operation := range []string{"summary", "acknowledge"} {
		t.Run(operation, func(t *testing.T) {
			discoveries, exchanges := 0, 0
			useConnect(t, func(context.Context, Options) (*http.Client, error) {
				discoveries++
				return nil, errors.New("must not discover inline")
			})
			room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				exchanges++
				return responseWith(http.StatusServiceUnavailable, `{"error":{"code":"not_admitted_draining","message":"draining"}}`), nil
			})})
			var err error
			if operation == "summary" {
				_, err = room.MailboxSummary(context.Background())
			} else {
				_, err = room.AcknowledgeEntries(context.Background(), []string{mailboxMessageID})
			}
			if APIErrorCode(err) != "not_admitted_draining" || discoveries != 0 || exchanges != 1 || room.Connected() {
				t.Fatalf("err=%v discoveries=%d exchanges=%d connected=%v", err, discoveries, exchanges, room.Connected())
			}
			select {
			case <-room.dormantWake:
			default:
				t.Fatal("passive contact loss did not wake the dormant probe loop")
			}
		})
	}
}

func TestMailboxFullMessageAndNoticeReadsKeepDocumentsWhole(t *testing.T) {
	text := strings.Repeat("quote: \"\x00\n", 3000)
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentUse {
			t.Error("foreground full-item read lost use intent")
		}
		var document map[string]any
		switch request.URL.Path {
		case "/v1/messages/" + mailboxMessageID:
			document = map[string]any{"id": mailboxMessageID, "content": map[string]string{"text": text, "format": "text/plain"}, "read_state": nil}
		case "/v1/members/mem_test/notices/" + mailboxNoticeID:
			document = map[string]any{"id": mailboxNoticeID, "state": "acknowledged", "body": map[string]string{"excerpt": text, "message_id": mailboxMessageID}}
		default:
			t.Errorf("unexpected full-item path: %s", request.URL.Path)
		}
		body, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		return responseWith(http.StatusOK, string(body)), nil
	})})
	message, err := room.Message(context.Background(), mailboxMessageID)
	if err != nil || message["content"].(map[string]any)["text"] != text {
		t.Fatalf("full message was shortened: %v", err)
	}
	notice, err := room.Notice(context.Background(), mailboxNoticeID)
	if err != nil || notice["body"].(map[string]any)["excerpt"] != text || notice["state"] != "acknowledged" {
		t.Fatalf("full acknowledged notice was shortened or unavailable: %v", err)
	}
}

func TestMailboxOperationsHaveBoundedExchanges(t *testing.T) {
	operations := map[string]func(*Room) error{
		"read": func(room *Room) error {
			_, err := room.Mailbox(context.Background(), connectorchat.MailboxRequest{})
			return err
		},
		"summary": func(room *Room) error { _, err := room.MailboxSummary(context.Background()); return err },
		"acknowledge": func(room *Room) error {
			_, err := room.AcknowledgeEntries(context.Background(), []string{mailboxMessageID})
			return err
		},
		"message": func(room *Room) error { _, err := room.Message(context.Background(), mailboxMessageID); return err },
		"notice":  func(room *Room) error { _, err := room.Notice(context.Background(), mailboxNoticeID); return err },
		"instruction": func(room *Room) error {
			_, err := room.Instruction(context.Background(), "chn_00000000000000000000000000")
			return err
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if _, bounded := request.Context().Deadline(); !bounded {
					t.Fatal("mailbox exchange has no deadline")
				}
				<-request.Context().Done()
				return nil, request.Context().Err()
			})})
			room.options.RequestTimeout = time.Millisecond
			if err := operation(room); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unbounded or misclassified timeout: %v", err)
			}
		})
	}
}

func TestMailboxInvalidInputAndFenceDoNotMakeRequests(t *testing.T) {
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("invalid or fenced mailbox operation made a request")
		return nil, io.ErrUnexpectedEOF
	})})
	if _, err := room.Mailbox(context.Background(), connectorchat.MailboxRequest{AfterSequence: -1}); err == nil {
		t.Fatal("negative cursor accepted")
	}
	if _, err := room.AcknowledgeEntries(context.Background(), []string{"bad"}); err == nil {
		t.Fatal("invalid acknowledgment accepted")
	}
	if _, err := room.Message(context.Background(), mailboxNoticeID); err == nil {
		t.Fatal("notice ID accepted as a message ID")
	}
	if _, err := room.Notice(context.Background(), mailboxMessageID); err == nil {
		t.Fatal("message ID accepted as a notice ID")
	}
	room.Fence()
	if _, err := room.MailboxSummary(context.Background()); !errors.Is(err, errClosed) {
		t.Fatalf("fenced summary = %v", err)
	}
	if _, err := room.AcknowledgeEntries(context.Background(), []string{mailboxMessageID}); !errors.Is(err, errClosed) {
		t.Fatalf("fenced acknowledgment = %v", err)
	}
}
