package configprovider

import "testing"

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
