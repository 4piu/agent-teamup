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
		func(v *RoomValues) { v.WatchInlineObservationMS++ }, func(v *RoomValues) { v.WatchDecisionDeadlineMS++ },
		func(v *RoomValues) { v.JobsRunningPerOwner++ }, func(v *RoomValues) { v.JobsRunningPerRoom++ },
		func(v *RoomValues) { v.NoticeBudgetPerOwner++ }, func(v *RoomValues) { v.JobRetentionHours++ },
		func(v *RoomValues) { v.RecoveryBackoffMinMS++ }, func(v *RoomValues) { v.RecoveryBackoffMaxMS++ },
		func(v *RoomValues) { v.WakeRetryMinMS++ }, func(v *RoomValues) { v.WakeRetryMaxMS++ },
		func(v *RoomValues) { v.OperationQueueCapacity++ }, func(v *RoomValues) { v.IdleTimeoutMS++ },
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

func TestSnapshotRejectsMismatchedRevisionAndInvalidValues(t *testing.T) {
	snapshot, _ := NewSnapshot(Defaults())
	snapshot.Revision = "00" + snapshot.Revision[2:]
	if snapshot.Validate() == nil {
		t.Fatal("mismatched revision accepted")
	}
	snapshot, _ = NewSnapshot(Defaults())
	snapshot.Values.MaxToolResultBytes = 0
	if snapshot.Validate() == nil {
		t.Fatal("invalid values accepted")
	}
}
