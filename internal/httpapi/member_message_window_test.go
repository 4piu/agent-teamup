package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"testing"
)

func TestMemberMessagesBeforeSequencePinsWindow(t *testing.T) {
	f := newMailboxAPIFixture(t)
	path := "/v1/members/" + f.agentMember + "/messages"
	var messages []messageDocument
	for i := 0; i < 5; i++ {
		messages = append(messages, admitMailboxMessage(t, f, fmt.Sprintf("window-%d", i)).Message)
	}
	// Capture the summary cursor, then admit newer messages before fetching.
	r := f.api.request(http.MethodGet, path+":summary", "", f.agentHandle, nil)
	if r.Code != http.StatusOK {
		t.Fatalf("summary: %d %s", r.Code, r.Body)
	}
	var summary struct {
		Through int64 `json:"through_sequence"`
	}
	decodeResponse(t, r, &summary)
	if summary.Through != messages[4].AcceptedSequence {
		t.Fatalf("summary cursor=%d want=%d", summary.Through, messages[4].AcceptedSequence)
	}
	for i := 5; i < 7; i++ {
		messages = append(messages, admitMailboxMessage(t, f, fmt.Sprintf("window-%d", i)).Message)
	}
	for _, tc := range []struct {
		name, query string
		indices     []int
		more        bool
	}{
		{"pinned newest", fmt.Sprintf("?after_sequence=%d&before_sequence=%d&order=newest&limit=2", messages[0].AcceptedSequence, summary.Through+1), []int{4, 3}, true},
		{"exclusive edges", fmt.Sprintf("?after_sequence=%d&before_sequence=%d&order=newest&limit=2", messages[1].AcceptedSequence, messages[4].AcceptedSequence), []int{3, 2}, false},
		{"ascending", fmt.Sprintf("?after_sequence=%d&before_sequence=%d&limit=2", messages[0].AcceptedSequence, summary.Through+1), []int{1, 2}, true},
		{"unbounded", "?order=newest&limit=2", []int{6, 5}, true},
		{"zero upper bound", "?before_sequence=0&order=newest&limit=2", []int{}, false},
		{"empty interval", fmt.Sprintf("?after_sequence=%d&before_sequence=%d", summary.Through, summary.Through), []int{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f.api.request(http.MethodGet, path+tc.query, "", f.agentHandle, nil)
			if r.Code != http.StatusOK {
				t.Fatalf("query %s: %d %s", tc.query, r.Code, r.Body)
			}
			assertContractSchema(t, "/components/schemas/MemberMessagePage", r.Body.Bytes())
			var page struct {
				Messages []messageDocument `json:"messages"`
				HasMore  bool              `json:"has_more"`
			}
			decodeResponse(t, r, &page)
			ids, want := []string{}, []string{}
			for _, message := range page.Messages {
				ids = append(ids, message.ID)
			}
			for _, index := range tc.indices {
				want = append(want, messages[index].ID)
			}
			if !reflect.DeepEqual(ids, want) || page.HasMore != tc.more {
				t.Fatalf("ids=%v more=%v want=%v more=%v", ids, page.HasMore, want, tc.more)
			}
		})
	}
	for _, query := range []string{"?before_sequence=-1", "?before_sequence=", "?before_sequence=1&before_sequence=2", "?before_sequence=01", "?before_sequence=1.5", "?before_sequence=9223372036854775808"} {
		r := f.api.request(http.MethodGet, path+query, "", f.agentHandle, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("invalid query %s: %d %s", query, r.Code, r.Body)
		}
	}
}

func TestMemberMessagesBeforeSequenceOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]struct {
			Get struct {
				Parameters []struct {
					Name, In string
					Required bool
					Schema   struct {
						Type    string
						Minimum *int64
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for _, parameter := range document.Paths["/v1/members/{member_id}/messages"].Get.Parameters {
		if parameter.Name == "before_sequence" {
			if parameter.In != "query" || parameter.Required || parameter.Schema.Type != "integer" || parameter.Schema.Minimum == nil || *parameter.Schema.Minimum != 0 {
				t.Fatalf("before_sequence schema=%+v", parameter)
			}
			return
		}
	}
	t.Fatal("messages route has no before_sequence parameter")
}
