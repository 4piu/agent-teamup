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
	_, overrides, problems := parseMemberFile("members/"+memberA+".json", []byte(`{"format_version":2,"land_message_bytes":512,"land_batch_bytes":512}`), room)
	if len(problems) != 0 || len(overrides) != 2 {
		t.Fatalf("joint override refused: %v", problems)
	}
	_, _, problems = parseMemberFile("members/"+memberA+".json", []byte(`{"format_version":2,"land_message_bytes":6000,"land_batch_bytes":5500}`), room)
	if len(problems) != 1 || problems[0].Key != "land_batch_bytes" {
		t.Fatalf("cross-field check lost: %v", problems)
	}
}

func TestMemberDeliveryBoundsUseResolvedRoomAndWholeOverride(t *testing.T) {
	member := "mem_00000000000000000000000000"
	name := "members/" + member + ".json"
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{"format_version":2,"land_message_bytes":6000,"land_batch_bytes":6500}`, true},
		{`{"format_version":2,"land_message_bytes":9000}`, false},
	} {
		files := map[string][]byte{settingsFile: []byte(`{"format_version":2,"max_message_bytes":8192,"land_message_bytes":7000,"land_batch_bytes":8000}`), name: []byte(tc.body)}
		state, _, problems := loadFiles([]string{name, settingsFile}, func(n string) ([]byte, bool, error) { b, ok := files[n]; return b, ok, nil }, Options{})
		_, present := state.Members[member]
		if present != tc.valid || (len(problems) == 0) != tc.valid {
			t.Fatalf("valid=%v got member=%v problems=%v", tc.valid, present, problems)
		}
	}
}
