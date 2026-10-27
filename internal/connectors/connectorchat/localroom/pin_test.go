package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestBootstrapCarriesPinnedIncarnationBeforeAnyRoomUse(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "same", true: "replacement"}[replacement], func(t *testing.T) {
			pin := connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 4}
			options := testOptions()
			options.PinnedMember = &pin
			server := &fakeServer{answer: func(r *http.Request, body string) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					return responseWith(http.StatusNoContent, ""), nil
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/sessions/agent" {
					t.Fatalf("used a room before validating its incarnation: %s %s", r.Method, r.URL.Path)
				}
				var request struct {
					Pin connectorchat.PinnedMember `json:"pinned_member"`
				}
				if err := json.Unmarshal([]byte(body), &request); err != nil || request.Pin.MemberID != pin.MemberID {
					t.Fatalf("pin lost on bootstrap: %s %v", body, err)
				}
				member := pin.MemberID
				epoch := pin.AuthorityEpoch
				if replacement {
					member = "mem_00000000000000000000000004"
					epoch = 1
				}
				encoded, _ := json.Marshal(map[string]any{"room_instructions": roomPolicyFixture(1, "base policy"), "session_handle": "ses_fixture", "member": map[string]any{"id": member, "authority_epoch": epoch}})
				return responseWith(http.StatusCreated, string(encoded)), nil
			}}
			room := &Room{options: options, connectSession: func(context.Context, Options) (*http.Client, error) { return server.client(), nil }}
			client, response, err := room.bootstrap(context.Background())
			if replacement {
				if !errors.Is(err, connectorchat.ErrPinConflict) || client != nil {
					t.Fatalf("replacement accepted: %+v %v", response, err)
				}
				if server.count("DELETE /v1/session ") != 1 {
					t.Fatal("replacement session not cleaned")
				}
			} else if err != nil || response.Member.AuthorityEpoch != 4 {
				t.Fatalf("same incarnation refused: %+v %v", response, err)
			}
		})
	}
}

func TestNewRoomInheritsHostPinAndNeverAdoptsReplacement(t *testing.T) {
	pin := connectorchat.PinnedMember{MemberID: "mem_00000000000000000000000000", AuthorityEpoch: 2}
	owner, _ := connectorchat.NewPinOwner(&pin)
	server := &fakeServer{answer: func(r *http.Request, body string) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/sessions/agent" {
			t.Fatalf("dismissed pin used room: %s %s", r.Method, r.URL.Path)
		}
		var request struct {
			Pin connectorchat.PinnedMember `json:"pinned_member"`
		}
		if err := json.Unmarshal([]byte(body), &request); err != nil || request.Pin.MemberID != pin.MemberID {
			t.Fatalf("child omitted host pin: %s %v", body, err)
		}
		return conflict("member_dismissed")
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
	for range 2 {
		room, err := New(connectorchat.WithPinOwner(context.Background(), owner), testOptions())
		if room != nil || !errors.Is(err, ErrMemberDismissed) {
			t.Fatalf("replacement reopened old identity: %v %v", room, err)
		}
	}
	if *owner.Pin() != pin {
		t.Fatal("refusal erased host identity")
	}
}
