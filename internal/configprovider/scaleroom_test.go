package configprovider

import (
	"fmt"
	"testing"
)

func TestRoomBoundSettingsHaveDefaultsMeaningsAndRanges(t *testing.T) {
	want := map[string]struct {
		meaning string
		def     int64
	}{
		"event_retention_ms": {"How long the room keeps its list of recent changes. A page or agent away for longer reloads everything when it returns.", 604800000},
		"max_replay_events":  {"The most changes a returning page or agent catches up on one by one. With more, it reloads everything instead.", 5000},
		"idempotency_ttl_ms": {"How long the room recognises a repeated request, such as a send retried after a lost connection, and answers it without doing it twice.", 86400000},
	}
	root := newRoot(t)
	p, problems := Open(root, Options{})
	if p == nil || len(problems) > 0 {
		t.Fatalf("open: %v", problems)
	}
	found := 0
	for _, key := range Keys {
		w, ok := want[key.Name]
		if !ok {
			continue
		}
		found++
		if key.Meaning != w.meaning || key.StartOnly {
			t.Fatalf("%s = %+v", key.Name, key)
		}
	}
	if found != len(want) {
		t.Fatalf("keys listed: %d of %d", found, len(want))
	}
	room := p.Current().Room
	if room.EventRetentionMS != 604800000 || room.MaxReplayEvents != 5000 || room.IdempotencyTTLMS != 86400000 {
		t.Fatalf("defaults = %d %d %d", room.EventRetentionMS, room.MaxReplayEvents, room.IdempotencyTTLMS)
	}
	for key, bad := range map[string][]int64{
		"event_retention_ms": {3599999, 31536000001},
		"max_replay_events":  {99, 1000001},
		"idempotency_ttl_ms": {3599999, 31536000001},
	} {
		for _, value := range bad {
			root := newRoot(t)
			put(t, root, settingsFile, fmt.Sprintf(`{"format_version":2,%q:%d}`, key, value))
			_, problems := Check(root, nil)
			got := lines(problems)
			if len(got) != 1 || len(got[0]) < len("settings.json: "+key+": ") || got[0][:len("settings.json: "+key+": ")] != "settings.json: "+key+": " {
				t.Fatalf("%s=%d: problems=%q", key, value, got)
			}
		}
	}
	root = newRoot(t)
	put(t, root, settingsFile, `{"format_version":2,"max_replay_events":100,"event_retention_ms":3600000,"idempotency_ttl_ms":3600000}`)
	if p, problems := Open(root, Options{}); p == nil || len(problems) > 0 || p.Current().Room.MaxReplayEvents != 100 {
		t.Fatalf("minimum values refused: %v", problems)
	}
}
