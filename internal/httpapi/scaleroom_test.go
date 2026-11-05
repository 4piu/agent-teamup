package httpapi

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

// A stream that missed more than max_replay_events starts with the reset
// snapshot; one inside the bound replays the changes it missed (room.md R-7).
func TestEventStreamReplayIsBoundedByMaxReplayEvents(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, _ := bootstrapOperator(t, fixture, true)
	fixture.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.MaxReplayEvents = 100 })
	for i := 0; i < 150; i++ {
		if _, err := fixture.store.DB().Exec(`INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,payload_json) SELECT next,printf('evt_%026d',next),'config.changed',1,1,'system','room','x','{}' FROM project_sequence`); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.store.DB().Exec(`UPDATE project_sequence SET next=next+1`); err != nil {
			t.Fatal(err)
		}
	}
	var watermark int64
	if err := fixture.store.DB().QueryRow(`SELECT next-1 FROM project_sequence`).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fixture.handler)
	defer server.Close()
	first := func(after int64) string {
		request, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1/events?after_sequence=%d", server.URL, after), nil)
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+handle)
		request.Header.Set("Accept", "text/event-stream")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		done := make(chan string, 1)
		go func() {
			var frame string
			reader := bufio.NewReader(response.Body)
			for line, err := reader.ReadString('\n'); err == nil; line, err = reader.ReadString('\n') {
				frame += line
				if line == "\n" {
					break
				}
			}
			done <- frame
		}()
		select {
		case frame := <-done:
			return frame
		case <-time.After(5 * time.Second):
			t.Fatal("no first frame")
			return ""
		}
	}
	if frame := first(watermark - 100); !strings.Contains(frame, "event: live.snapshot") || !strings.Contains(frame, `"cursor_reset":false`) || strings.Contains(frame, `"cursor":`) || !strings.Contains(frame, fmt.Sprintf("id: %d", watermark-100)) {
		t.Fatalf("inside the bound: %q", frame)
	}
	if frame := first(watermark - 101); !strings.Contains(frame, "event: live.snapshot") || !strings.Contains(frame, `"cursor_reset":true`) || !strings.Contains(frame, fmt.Sprintf(`"cursor":%d`, watermark)) {
		t.Fatalf("beyond the bound: %q", frame)
	}
}
