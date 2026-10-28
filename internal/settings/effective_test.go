package settings

import (
	"strings"
	"testing"
)

func roomSnapshotForTest(t *testing.T) Snapshot {
	t.Helper()
	snapshot, err := NewSnapshot(Defaults())
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestEffectiveForAppliesOverridesAndKeepsTheRest(t *testing.T) {
	room := roomSnapshotForTest(t)
	effective, err := EffectiveFor(room, map[string]int64{"normal_delay_ms": 2000, "low_delay_ms": -1})
	if err != nil {
		t.Fatal(err)
	}
	if effective.Values.NormalDelayMS != 2000 || effective.Values.LowDelayMS != -1 {
		t.Fatalf("overrides not applied: %+v", effective.Values)
	}
	if effective.Values.MaxMessageBytes != room.Values.MaxMessageBytes || effective.Values.AmendMS != room.Values.AmendMS {
		t.Fatalf("a key without an override changed: %+v", effective.Values)
	}
	if effective.Revision == room.Revision {
		t.Fatal("an override left the revision unchanged")
	}
	if err := effective.Validate(); err != nil {
		t.Fatalf("effective snapshot is not valid: %v", err)
	}
}

// A member with no override still gets its own hash: the revision is the hash
// of exactly the effective values, so it equals the room-values hash.
func TestEffectiveForWithoutOverridesIsTheHashOfTheRoomValues(t *testing.T) {
	room := roomSnapshotForTest(t)
	effective, err := EffectiveFor(room, nil)
	if err != nil {
		t.Fatal(err)
	}
	if effective.Revision != room.Revision || effective.Values != room.Values {
		t.Fatalf("no overrides must reproduce the room values and their hash: %+v vs %+v", effective, room)
	}
}

func TestEffectiveForRevisionDependsOnlyOnTheEffectiveValues(t *testing.T) {
	room := roomSnapshotForTest(t)
	b, _ := EffectiveFor(room, nil)
	for _, a := range []map[string]int64{{"normal_delay_ms": 1}, {"normal_delay_ms": 3600000}, {"low_delay_ms": 0}} {
		if _, err := EffectiveFor(room, a); err != nil {
			t.Fatal(err)
		}
		again, _ := EffectiveFor(room, nil)
		if again.Revision != b.Revision {
			t.Fatalf("A's overrides %v changed B's revision", a)
		}
	}
	first, _ := EffectiveFor(room, map[string]int64{"normal_delay_ms": 5})
	second, _ := EffectiveFor(room, map[string]int64{"normal_delay_ms": 5})
	other, _ := EffectiveFor(room, map[string]int64{"normal_delay_ms": 6})
	if first.Revision != second.Revision || first.Revision == other.Revision {
		t.Fatalf("revision is not a pure function of the effective values: %s %s %s", first.Revision, second.Revision, other.Revision)
	}
}

func TestEffectiveForRefusesUnknownKeysAndOutOfRangeValues(t *testing.T) {
	room := roomSnapshotForTest(t)
	for name, overrides := range map[string]map[string]int64{
		"unknown key":     {"no_such_key": 1},
		"above the range": {"normal_delay_ms": 3600001},
		"below the range": {"normal_delay_ms": -1},
		"low below -1":    {"low_delay_ms": -2},
	} {
		_, err := EffectiveFor(room, overrides)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		for key := range overrides {
			if !strings.Contains(err.Error(), key) {
				t.Fatalf("%s: error %q does not name %s", name, err, key)
			}
		}
	}
}
