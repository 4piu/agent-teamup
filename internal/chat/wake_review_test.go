package chat

import (
	"encoding/json"
	"testing"
	"time"
)

func TestNormalResetCannotSuppressANewPriorityWake(t *testing.T) {
	for _, reset := range []string{"registration", "reminder"} {
		t.Run(reset, func(t *testing.T) {
			room := newWakeRoom(t, time.Minute)
			room.send(t, "normal", "normal")
			_ = room.wakes(t)
			if reset == "registration" {
				again, _, err := room.repo.RegisterLive(room.ctx, room.agent.Issued.Handle)
				if err != nil {
					t.Fatal(err)
				}
				defer room.repo.UnregisterLive(again)
			} else {
				room.scheduler.fireAll()
			}
			got := room.wakes(t)
			if len(got) != 1 || got[0].Kind != WakeNormal {
				t.Fatalf("normal reset: %+v", got)
			}
			room.send(t, "priority-after-reset", "priority")
			got = room.wakes(t)
			if len(got) != 1 || got[0].Kind != WakePriority {
				t.Fatalf("priority suppressed by normal reset: %+v", got)
			}
		})
	}
}

func TestDrainedWakeKeepsEmptyHintArrays(t *testing.T) {
	room := newWakeRoom(t, 0)
	room.send(t, "normal-array", "normal")
	got := room.wakes(t)
	if len(got) != 1 {
		t.Fatal(got)
	}
	data, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if _, ok := value["priority_ids"].([]any); !ok {
		t.Fatalf("frame hint is not an array: %s", data)
	}
}
