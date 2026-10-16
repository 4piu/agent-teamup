package httpapi

import (
	"fmt"
	"net/http"
	"testing"
)

func TestGlobalHumanAccessWithoutAgentCohort(t *testing.T) {
	f := newMailboxAPIFixture(t)
	channel := f.api.request(http.MethodGet, "/v1/channels/"+f.channelID, "", f.operator, nil)
	var global channelDocument
	decodeResponse(t, channel, &global)
	if channel.Code != http.StatusOK || !global.Global || global.ID != f.channelID {
		t.Fatalf("human global channel read=%d %s", channel.Code, channel.Body.String())
	}

	cohort := f.api.request(http.MethodGet, "/v1/channels/"+f.channelID+"/cohort", "", f.operator, nil)
	var assigned cohortDocument
	decodeResponse(t, cohort, &assigned)
	if cohort.Code != http.StatusOK || len(assigned.MemberIDs) != 1 || assigned.MemberIDs[0] != f.agentMember || f.humanID == f.agentMember {
		t.Fatalf("global cohort must contain the agent, not the human: status=%d body=%s", cohort.Code, cohort.Body.String())
	}

	// The human is neither in the agent cohort, the sender, nor a recipient.
	// History and a direct read must still expose this room message to them.
	created := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, "global-human-read"), f.agentHandle,
		map[string]string{"Idempotency-Key": "global-human-read"})
	var admitted messageAdmissionDocument
	decodeResponse(t, created, &admitted)
	if created.Code != http.StatusCreated || admitted.Message.SenderMemberID != f.agentMember || len(admitted.Message.RecipientMemberIDs) != 1 || admitted.Message.RecipientMemberIDs[0] != f.agentMember {
		t.Fatalf("agent-only message=%d %s", created.Code, created.Body.String())
	}
	history := f.api.request(http.MethodGet, "/v1/messages?channel_id="+f.channelID, "", f.operator, nil)
	var page struct {
		Messages []messageDocument `json:"messages"`
	}
	decodeResponse(t, history, &page)
	if history.Code != http.StatusOK || len(page.Messages) != 1 || page.Messages[0].ID != admitted.Message.ID {
		t.Fatalf("human global history=%d %s", history.Code, history.Body.String())
	}
	read := f.api.request(http.MethodGet, "/v1/messages/"+admitted.Message.ID, "", f.operator, nil)
	var message messageDocument
	decodeResponse(t, read, &message)
	if read.Code != http.StatusOK || message.ID != admitted.Message.ID || message.ChannelID != f.channelID || message.Content.Text != admitted.Message.Content.Text {
		t.Fatalf("human global message read=%d %s", read.Code, read.Body.String())
	}
}

func TestGlobalExplicitRecipientDoesNotBroadcast(t *testing.T) {
	f := newMailboxAPIFixture(t)
	join := f.api.request(http.MethodPost, "/v1/sessions/agent:join",
		`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"global-observer","display_name":"Global observer","idempotency_key":"global-observer-join"}`, "", nil)
	if join.Code != http.StatusOK {
		t.Fatalf("observer join=%d %s", join.Code, join.Body.String())
	}
	attached := f.api.request(http.MethodPost, "/v1/sessions/agent",
		`{"adapter_id":"fixture.local","adapter_version":"1","subject_namespace":"fixture","subject_value":"global-observer","display_name":"Global observer"}`, "", nil)
	var observer agentBootstrapResponse
	decodeResponse(t, attached, &observer)
	if attached.Code != http.StatusCreated || observer.Member.ID == f.agentMember || observer.SessionHandle == "" {
		t.Fatalf("observer attach=%d %s", attached.Code, attached.Body.String())
	}

	cohort := f.api.request(http.MethodGet, "/v1/channels/"+f.channelID+"/cohort", "", f.operator, nil)
	var assigned cohortDocument
	decodeResponse(t, cohort, &assigned)
	if cohort.Code != http.StatusOK || len(assigned.MemberIDs) != 2 {
		t.Fatalf("global cohort=%d %s", cohort.Code, cohort.Body.String())
	}
	for _, memberID := range []string{f.agentMember, observer.Member.ID} {
		if assigned.MemberIDs[0] != memberID && assigned.MemberIDs[1] != memberID {
			t.Fatalf("global cohort %v missing %s", assigned.MemberIDs, memberID)
		}
	}

	admitted := admitMailboxMessage(t, f, "global-explicit-recipient")
	if len(admitted.Message.RecipientMemberIDs) != 1 || admitted.Message.RecipientMemberIDs[0] != f.agentMember {
		t.Fatalf("explicit recipient expanded: %v", admitted.Message.RecipientMemberIDs)
	}
	for _, member := range []struct {
		name, id, handle string
		wantUnread       int64
	}{
		{"recipient", f.agentMember, f.agentHandle, 1},
		{"other global agent", observer.Member.ID, observer.SessionHandle, 0},
		{"human sender", f.humanID, f.operator, 0},
	} {
		t.Run(member.name, func(t *testing.T) {
			inbox := f.api.request(http.MethodGet, fmt.Sprintf("/v1/members/%s/inbox", member.id), "", member.handle, nil)
			var page inboxPageDocument
			decodeResponse(t, inbox, &page)
			if inbox.Code != http.StatusOK || page.UnreadTotal != member.wantUnread || int64(len(page.Messages)) != member.wantUnread || len(page.Notices) != 0 || page.HasMore {
				t.Fatalf("inbox=%d %s; want %d message(s)", inbox.Code, inbox.Body.String(), member.wantUnread)
			}
			if member.wantUnread == 1 && page.Messages[0].ID != admitted.Message.ID {
				t.Fatalf("recipient got message %s, want %s", page.Messages[0].ID, admitted.Message.ID)
			}
		})
	}
}
