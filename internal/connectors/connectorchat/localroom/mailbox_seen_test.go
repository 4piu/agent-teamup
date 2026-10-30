package localroom

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

type failSeenOutput struct{}

func (failSeenOutput) Write([]byte) (int, error) { return 0, errors.New("output lost") }

func TestSeenTransportIsPassiveBoundedAndDoesNotRetryOrFetch(t *testing.T) {
	calls := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_test/inbox:seen" || request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Errorf("request=%s %s %v", request.Method, request.URL.Path, request.Header)
		}
		if _, ok := request.Context().Deadline(); !ok {
			t.Error("missing timeout")
		}
		<-request.Context().Done()
		return nil, request.Context().Err()
	})})
	room.options.RequestTimeout = 10 * time.Millisecond
	if _, err := room.MarkSeen(context.Background(), []string{mailboxMessageID}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout=%v", err)
	}
	if calls != 1 {
		t.Fatalf("report retried/fetched: %d", calls)
	}
	if _, err := room.MarkSeen(context.Background(), []string{mailboxNoticeID}); err == nil || calls != 1 {
		t.Fatalf("notice report=%v calls=%d", err, calls)
	}
}

func TestOneCallReportsOnlyAfterSuccessfulOutputAndBeforeSessionClose(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed-output", true: "successful-output"}[success], func(t *testing.T) {
			ctx := context.Background()
			room, repo, _ := mailboxCoreClient(t)
			channels, err := repo.ListChannels(ctx, chat.EventViewer{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := room.Send(ctx, connectorchat.SendRequest{IdempotencyKey: "onecall-seen", ChannelID: channels[0].ID, RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: "one whole message", Priority: "normal"})
			if err != nil {
				t.Fatal(err)
			}
			id := result["message"].(map[string]any)["id"].(string)
			var output io.Writer = failSeenOutput{}
			if success {
				output = &bytes.Buffer{}
			}
			err = connectorchat.RunOneCall(ctx, strings.NewReader(`{"id":"`+id+`"}`), output, "message", func(context.Context) (connectorchat.ToolRoom, error) { return room, nil })
			if (err == nil) != success {
				t.Fatalf("onecall=%v", err)
			}
			message, err := repo.GetMessageFor(ctx, chat.EventViewer{}, id)
			if err != nil || (message.ReadState[0].SeenAt != nil) != success {
				t.Fatalf("seen=%#v %v", message, err)
			}
		})
	}
}

func TestOnlyWholePresentationReportsSeenAndExcerptsOrFetchesDoNot(t *testing.T) {
	ctx := context.Background()
	room, repo, ready := mailboxCoreClient(t)
	channels, err := repo.ListChannels(ctx, chat.EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, key := range []string{"selected-excerpt", "withheld-content"} {
		result, err := room.Send(ctx, connectorchat.SendRequest{IdempotencyKey: key, ChannelID: channels[0].ID, RecipientMemberIDs: []string{room.Attachment().MemberID}, Text: strings.Repeat(key, 150), Priority: "normal"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, result["message"].(map[string]any)["id"].(string))
	}
	snapshot, err := room.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	policy := settings.Defaults()
	p, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, func(text string) (int, error) { return len(text), nil })
	if err != nil {
		t.Fatal(err)
	}
	page, err := room.Mailbox(ctx, connectorchat.MailboxRequest{})
	if err != nil {
		t.Fatal(err)
	}
	firstPage := page
	firstPage.Messages = page.Messages[:1]
	firstPage.HasMore = true
	first, err := connectorchat.RenderMailboxPage(firstPage, connectorchat.MailboxRequest{}, p)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = first.EncodedBytes
	selected, err := connectorchat.RenderMailboxPage(page, connectorchat.MailboxRequest{}, p)
	if err != nil || len(selected.PresentedIDs) != 1 || selected.PresentedIDs[0] != ids[0] || !strings.Contains(selected.Text, "excerpt: true") {
		t.Fatalf("selected=%#v %v", selected, err)
	}
	assertSeen := func(id string, want bool) {
		t.Helper()
		message, err := repo.GetMessageFor(ctx, chat.EventViewer{}, id)
		if err != nil || (message.ReadState[0].SeenAt != nil) != want {
			t.Fatalf("seen=%#v %v", message, err)
		}
	}
	assertSeen(ids[0], false)
	assertSeen(ids[1], false)
	if _, err := room.Mailbox(ctx, connectorchat.MailboxRequest{}); err != nil {
		t.Fatal(err)
	}
	// A raw full-body read is still only a fetch, until its final presentation.
	if _, err := room.Message(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	assertSeen(ids[1], false)
	connectorchat.ReportMailboxSeen(ctx, room, selected)
	assertSeen(ids[0], false)
	document, err := room.Message(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	whole, err := connectorchat.RenderFullMessage(document, p)
	if err != nil {
		t.Fatal(err)
	}
	connectorchat.ReportMailboxSeen(ctx, room, whole)
	assertSeen(ids[0], true)
	assertSeen(ids[1], false)
	page, err = room.Mailbox(ctx, connectorchat.MailboxRequest{})
	if err != nil || page.UnseenTotal != 1 {
		t.Fatalf("Seen did not remove the presented message from inbox: %#v %v", page, err)
	}
	// The report is a finalizer even once ordinary reads are unavailable.
	repo.BeginDrain()
	ready.Store(false)
	items, err := room.MarkSeen(ctx, []string{ids[1]})
	if err != nil || len(items.Items) != 1 || items.Items[0].SeenAt == nil {
		t.Fatalf("drain=%#v %v", items, err)
	}
	assertSeen(ids[1], true)
}
