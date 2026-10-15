package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// paddingReader makes a response exceed the transport guard without allocating
// a large fixture or depending on raw-text-to-JSON size estimates.
type paddingReader struct{}

func (paddingReader) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = ' '
	}
	return len(p), nil
}

func oversizedPageResponse() *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(io.LimitReader(paddingReader{}, maximumResponseBody+1))}
}

func TestRawMailboxPageShrinksWithoutSkippingOrChangingFilters(t *testing.T) {
	var limits []int
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		limit, _ := strconv.Atoi(query.Get("limit"))
		limits = append(limits, limit)
		if request.URL.Path != "/v1/members/mem_test/inbox" || query.Get("after_sequence") != "42" || query.Get("channel_id") != "chn_selected" {
			t.Errorf("retry changed traversal: %s", request.URL)
		}
		if request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Error("passive retry became a use")
		}
		if limit > 2 {
			return oversizedPageResponse(), nil
		}
		return responseWith(http.StatusOK, `{"messages":[{"id":"`+mailboxMessageID+`","accepted_sequence":43}],"notices":[],"has_more":true,"next_after_sequence":43,"unread_total":99}`), nil
	})})
	query := connectorchat.MailboxRequest{AfterSequence: 42, ChannelID: "chn_selected", Limit: 9}
	page, err := room.Mailbox(connectorchat.Passive(context.Background()), query)
	if err != nil || !page.HasMore || page.NextAfterSequence != 43 || len(page.Messages) != 1 || !reflect.DeepEqual(limits, []int{9, 4, 2}) {
		t.Fatalf("page=%+v limits=%v err=%v", page, limits, err)
	}
	if query.Limit != 9 || !room.Connected() {
		t.Fatal("retry mutated caller input or disconnected a healthy room")
	}
}

func TestRawHistoryPageShrinksAtTheSameBoundary(t *testing.T) {
	for _, direction := range []string{"after_sequence", "at_or_before_sequence"} {
		t.Run(direction, func(t *testing.T) {
			var limits []int
			room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				q := request.URL.Query()
				limit, _ := strconv.Atoi(q.Get("limit"))
				limits = append(limits, limit)
				if request.URL.Path != "/v1/messages" || q.Get(direction) != "42" || q.Get("channel_id") != "chn_selected" || q.Get("sender_member_id") != "mem_sender" || q.Get("priority") != "priority" || q.Get("q") != "café \"quoted words\" pref*" {
					t.Errorf("retry changed traversal: %s", request.URL)
				}
				if limit > 1 {
					return oversizedPageResponse(), nil
				}
				return responseWith(http.StatusOK, `{"messages":[{"id":"whole"}],"has_more":true}`), nil
			})})
			boundary := int64(42)
			query := connectorchat.HistoryRequest{ChannelID: "chn_selected", SenderMemberID: "mem_sender", Priority: "priority", Limit: 3, Query: "café \"quoted words\" pref*"}
			if direction == "after_sequence" {
				query.AfterSequence = &boundary
			} else {
				query.AtOrBeforeSequence = &boundary
			}
			page, err := room.History(context.Background(), query, false)
			if err != nil || page["has_more"] != true || !reflect.DeepEqual(limits, []int{3, 1}) {
				t.Fatalf("page=%v limits=%v err=%v", page, limits, err)
			}
		})
	}
}

func TestRawPageDoesNotRetryInvalidOrSingleOversizedResponses(t *testing.T) {
	for _, name := range []string{"invalid", "single", "server"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				switch name {
				case "single":
					return oversizedPageResponse(), nil
				case "server":
					return responseWith(http.StatusBadRequest, `{"error":{"code":"invalid_request"}}`), nil
				default:
					return responseWith(http.StatusOK, `{} trailing`), nil
				}
			})})
			_, err := room.Mailbox(context.Background(), connectorchat.MailboxRequest{Limit: 1})
			if err == nil || calls != 1 || (name == "single" && !errors.Is(err, errResponseTooLarge)) || (name == "invalid" && !strings.Contains(err.Error(), "invalid JSON")) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

// The question-batch queue shrinks an oversized raw page like inbox and
// history: same path, state and cursor, then a complete item is presented and
// the continuation follows it.
func TestRawQuestionBatchPageShrinksAtTheSameBoundary(t *testing.T) {
	var limits []int
	item := `{"id":"` + mailboxMessageID + `","accepted_sequence":43,"sender_member_id":"mem_other","channel_id":"chn_selected","recipient_member_ids":["mem_test"],` +
		`"priority":"normal","created_at":"2026-10-15T09:00:00Z","content":{"format":"text/plain","text":"Questions."},"read_state":[{"member_id":"mem_test","state":"unread"}],` +
		`"question_batch":{"answerer_member_id":"mem_test","state":"answered","sequence":50,"questions":[{"id":"q1","prompt":"Which?","multi_select":false,"choices":[{"id":"a","label":"A","recommended":false}]}],` +
		`"answers":[{"question_id":"q1","choice_ids":["a"],"text":""}],"closed_by_member_id":"mem_test","closed_at":"2026-10-15T10:00:00Z","reply_status":"sent","reply_message_id":"msg_00000000000000000000000001"}}`
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		query := request.URL.Query()
		limit, _ := strconv.Atoi(query.Get("limit"))
		limits = append(limits, limit)
		if request.URL.Path != "/v1/members/mem_test/question-batches" || query.Get("state") != "answered" || query.Get("after_sequence") != "42" {
			t.Errorf("retry changed traversal: %s", request.URL)
		}
		if limit > 1 {
			return oversizedPageResponse(), nil
		}
		return responseWith(http.StatusOK, `{"items":[`+item+`],"next_after_sequence":43,"has_more":true,"total":7}`), nil
	})})
	query := connectorchat.QuestionBatchesRequest{State: "answered", AfterSequence: 42, Limit: 5}
	raw, _ := json.Marshal(query)
	presentation := connectorchat.MailboxPresentation{SelfMemberID: "mem_test", Members: []connectorchat.Member{{ID: "mem_test", DisplayName: "Me"}, {ID: "mem_other", DisplayName: "Other"}},
		ChannelNames: map[string]string{"chn_selected": "selected"}, ExcerptBytes: 512, MaxBytes: 64 << 10,
		EncodedSize: func(text string) (int, error) { frame, err := json.Marshal(text); return len(frame), err }}
	result, err := connectorchat.ExecuteRenderedTool(context.Background(), room, connectorchat.ToolQuestionBatches, raw, presentation)
	if err != nil || !reflect.DeepEqual(limits, []int{5, 2, 1}) {
		t.Fatalf("result=%+v limits=%v err=%v", result, limits, err)
	}
	if !reflect.DeepEqual(result.PresentedIDs, []string{mailboxMessageID}) || result.NextAfterSequence != 43 ||
		!strings.Contains(result.Text, `"after_sequence":43`) || !strings.Contains(result.Text, `"state":"answered"`) || !strings.Contains(result.Text, `  Answer: ["a"]`) {
		t.Fatalf("rendered page:\n%s\n%+v", result.Text, result)
	}
}
