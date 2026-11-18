package connectorchat

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestBootstrapBodyUsesExactProfileIdentity(t *testing.T) {
	body, err := BootstrapBody(Profile{
		AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1",
		DisplayPrefix: "Fixture", Description: "Fixture conversation",
	}, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if json.Unmarshal(body, &value) != nil || value["display_name"] != "Fixture 11111111" || value["subject_namespace"] != "fixture/session-v1" {
		t.Fatalf("body=%s", body)
	}
}

func TestAssignedContextFiltersWithoutReordering(t *testing.T) {
	var snapshot ContextSnapshot
	snapshot.Cohorts = append(snapshot.Cohorts,
		struct {
			ChannelID string   `json:"channel_id"`
			MemberIDs []string `json:"member_ids"`
		}{ChannelID: "global", MemberIDs: []string{"other", "member"}},
		struct {
			ChannelID string   `json:"channel_id"`
			MemberIDs []string `json:"member_ids"`
		}{ChannelID: "engineering", MemberIDs: []string{"member"}},
	)
	snapshot.Instructions = []Instruction{{ChannelID: "engineering", Text: "build", Revision: 2}, {ChannelID: "global", Text: "room", Revision: 1}, {ChannelID: "other", Text: "ignore", Revision: 3}}
	channels, instructions := AssignedContext(snapshot, "member")
	if !reflect.DeepEqual(channels, []string{"global", "engineering"}) || !reflect.DeepEqual(instructions, []Instruction{{ChannelID: "engineering", Text: "build", Revision: 2}, {ChannelID: "global", Text: "room", Revision: 1}}) {
		t.Fatalf("channels=%v instructions=%v", channels, instructions)
	}
}

func TestBootstrapStaticDisplayNameDoesNotChangeIdentity(t *testing.T) {
	const subject = "11111111-1111-4111-8111-111111111111"
	body, err := BootstrapBody(Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1", DisplayPrefix: "Fixture", DisplayName: "Fixture worker", Description: "Fixture conversation"}, subject)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if json.Unmarshal(body, &value) != nil || value["display_name"] != "Fixture worker" || value["subject_value"] != subject || value["subject_namespace"] != "fixture/session-v1" {
		t.Fatalf("body=%s", body)
	}
}

func TestBootstrapEmptyDescriptionIsSentAndAccepted(t *testing.T) {
	body, err := BootstrapBody(Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture/session-v1", DisplayPrefix: "Fixture"}, "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if json.Unmarshal(body, &value) != nil {
		t.Fatalf("body=%s", body)
	}
	if d, ok := value["description"]; !ok || d != "" {
		t.Fatalf("description=%v present=%v body=%s", d, ok, body)
	}
}
