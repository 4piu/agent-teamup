package settings

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSnapshotJSONRequiresEveryTypedRoomField(t *testing.T) {
	value := Defaults()
	value.NormalDelayMS = 0
	snapshot, err := NewSnapshot(value)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(snapshot)
	for _, replacement := range []string{"", `"normal_delay_ms":null,`} {
		altered := strings.Replace(string(raw), `"normal_delay_ms":0,`, replacement, 1)
		var decoded Snapshot
		if json.Unmarshal([]byte(altered), &decoded) == nil {
			t.Fatalf("accepted incomplete snapshot: %s", altered)
		}
	}
}

func TestSnapshotRevisionCoversEveryRoomValue(t *testing.T) {
	base := Defaults()
	first, err := NewSnapshot(base)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewSnapshot(base)
	if err != nil || second.Revision != first.Revision {
		t.Fatalf("equal values changed revision: %q %q %v", first.Revision, second.Revision, err)
	}

	values := RoomValuesFrom(base)
	mutations := []func(*RoomValues){
		func(v *RoomValues) { v.WakeRetryMinMS++ }, func(v *RoomValues) { v.WakeRetryMaxMS++ },
		func(v *RoomValues) { v.IdleTimeoutMS++ },
		func(v *RoomValues) { v.MaxMessageBytes++ }, func(v *RoomValues) { v.MaxToolResultBytes++ },
		func(v *RoomValues) { v.WakeInboxBytes++ },
		func(v *RoomValues) { v.MaxAttachmentBytes++ }, func(v *RoomValues) { v.MaxMessageAttachments++ },
		func(v *RoomValues) { v.ExcerptBytes++ }, func(v *RoomValues) { v.NormalDelayMS++ },
		func(v *RoomValues) { v.LowDelayMS++ }, func(v *RoomValues) { v.AmendMS++ },
		func(v *RoomValues) { v.MaxAmendments++ }, func(v *RoomValues) { v.ServiceChangeRatePerS++ },
		func(v *RoomValues) { v.ServiceChangeBurst++ }, func(v *RoomValues) { v.EventBatchWindowMS++ },
	}
	for i, mutate := range mutations {
		changed := values
		mutate(&changed)
		revision, err := roomRevision(changed)
		if err != nil {
			t.Fatal(err)
		}
		if revision == first.Revision {
			t.Fatalf("mutation %d did not change revision", i)
		}
	}

	withoutLifecycle := base
	withoutLifecycle.DormantProbeIntervalMS++
	lifecycleOnly, err := NewSnapshot(withoutLifecycle)
	if err != nil || lifecycleOnly.Revision != first.Revision {
		t.Fatalf("lifecycle field changed room revision: %v", err)
	}
}

// A snapshot carries the room's configuration revision (12 hex characters),
// which identifies the configuration files, not these values.
func TestSnapshotCarriesTheConfigurationRevision(t *testing.T) {
	snapshot, err := NewSnapshotAt("0123456789ab", Defaults())
	if err != nil || snapshot.Revision != "0123456789ab" {
		t.Fatalf("%+v %v", snapshot, err)
	}
	for _, bad := range []string{"", "0123456789a", "0123456789abc", "0123456789AB", "0123456789xy", strings.Repeat("0", 64)} {
		if _, err := NewSnapshotAt(bad, Defaults()); err == nil {
			t.Fatalf("revision %q accepted", bad)
		}
	}
}

func TestSnapshotRejectsMismatchedRevisionAndInvalidValues(t *testing.T) {
	snapshot, _ := NewSnapshot(Defaults())
	snapshot.Revision = "zz" + snapshot.Revision[2:]
	if snapshot.Validate() == nil {
		t.Fatal("malformed revision accepted")
	}
	snapshot, _ = NewSnapshot(Defaults())
	snapshot.Values.MaxToolResultBytes = 0
	if snapshot.Validate() == nil {
		t.Fatal("invalid values accepted")
	}
}
