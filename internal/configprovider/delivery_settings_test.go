package configprovider

import (
	"github.com/4piu/agent-teamup/internal/settings"
	"testing"
)

func TestMemberOverridesReportEveryBadKeyBeforeCrossFieldValidation(t *testing.T) {
	room, err := settings.NewSnapshot(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	_, _, problems := parseMemberFile("members/"+memberA+".json", []byte(`{"format_version":2,"normal_delay_ms":-1,"low_delay_ms":-2,"fetch_interval_ms":999,"land_message_count":101,"land_message_bytes":20000,"land_batch_bytes":262145}`), room)
	want := map[string]bool{"normal_delay_ms": true, "low_delay_ms": true, "fetch_interval_ms": true, "land_message_count": true, "land_message_bytes": true, "land_batch_bytes": true}
	for _, p := range problems {
		if !want[p.Key] {
			t.Fatalf("unexpected/duplicate problem: %v", problems)
		}
		delete(want, p.Key)
	}
	if len(want) != 0 {
		t.Fatalf("missing refused keys %v: %v", want, problems)
	}
}

// The two removed keys are refused in a member file with their reason.
func TestMemberFileRefusesRemovedLandingKeysWithTheirReason(t *testing.T) {
	room, err := settings.NewSnapshot(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	_, _, problems := parseMemberFile("members/"+memberA+".json", []byte(`{"format_version":2,"land_message_bytes":512,"land_batch_bytes":512}`), room)
	want := map[string]string{
		"land_message_bytes": "members/" + memberA + ".json: land_message_bytes: was removed; a landed message is always shown whole; delete the key",
		"land_batch_bytes":   "members/" + memberA + ".json: land_batch_bytes: was removed; a landing holds as many whole messages as the app accepts, up to land_message_count; delete the key",
	}
	if len(problems) != 2 {
		t.Fatalf("problems = %v", problems)
	}
	for _, p := range problems {
		if p.String() != want[p.Key] {
			t.Fatalf("problem %q, want %q", p.String(), want[p.Key])
		}
	}
}

func TestMemberDeliveryBoundsUseResolvedRoomAndWholeOverride(t *testing.T) {
	member := "mem_00000000000000000000000000"
	name := "members/" + member + ".json"
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{"format_version":2,"land_message_count":3,"fetch_interval_ms":5000}`, true},
		{`{"format_version":2,"land_message_count":101}`, false},
		{`{"format_version":2,"land_message_bytes":9000}`, false},
	} {
		files := map[string][]byte{settingsFile: []byte(`{"format_version":2,"max_message_bytes":8192}`), name: []byte(tc.body)}
		state, _, problems := loadSelectedFiles([]string{name, settingsFile}, func(n string) ([]byte, bool, error) { b, ok := files[n]; return b, ok, nil }, Options{}, nil)
		_, present := state.Members[member]
		if present != tc.valid || (len(problems) == 0) != tc.valid {
			t.Fatalf("valid=%v got member=%v problems=%v", tc.valid, present, problems)
		}
	}
}
