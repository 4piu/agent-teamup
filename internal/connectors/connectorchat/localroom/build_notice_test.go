package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func buildRoomClient(state string, bodies *[]string) *http.Client {
	member := `{"id":"mem_00000000000000000000000004","authority_epoch":1`
	if state != "" {
		member += `,"connector_build_state":"` + state + `"`
	}
	member += `}`
	return &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch {
		case request.URL.Path == "/v1/sessions/agent":
			data := make([]byte, 0, 1024)
			buffer := make([]byte, 1024)
			for {
				count, err := request.Body.Read(buffer)
				data = append(data, buffer[:count]...)
				if err != nil {
					break
				}
			}
			*bodies = append(*bodies, string(data))
			return responseWith(201, `{"room_instructions":`+roomPolicyFixtureJSON+`,"session_handle":"ses_new","session":{"id":"lsn_new"},"member":`+member+`}`), nil
		case request.Method == http.MethodDelete:
			return responseWith(204, ""), nil
		case request.URL.Path == "/v1/snapshot":
			return responseWith(200, `{"room_instructions":`+roomPolicyFixtureJSON+`}`), nil
		}
		return responseWith(200, `{}`), nil
	})}
}

func establishWith(t *testing.T, room *Room, state string, bodies *[]string) {
	t.Helper()
	client := buildRoomClient(state, bodies)
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return client, nil })
	if err := room.establish(room.ctx, room.session.generation, false); err != nil {
		t.Fatal(err)
	}
}

func newBuildRoom(t *testing.T) *Room {
	t.Helper()
	options := testOptions()
	_ = options.normalize()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &Room{options: options, ctx: ctx, cancel: cancel}
}

// An external connector reports its build at every attach. When the server
// reads it as different, the room holds one notice for that session; a
// delivered result spends it, and a new attach resets it.
func TestAttachReportsTheBuildAndHoldsOneNoticePerMismatchedSession(t *testing.T) {
	room := newBuildRoom(t)
	var bodies []string
	establishWith(t, room, "different", &bodies)
	var report struct {
		ConnectorBuild *buildinfo.Identity `json:"connector_build"`
	}
	if json.Unmarshal([]byte(bodies[0]), &report) != nil || report.ConnectorBuild == nil || *report.ConnectorBuild != buildinfo.CurrentIdentity() {
		t.Fatalf("attach body = %s", bodies[0])
	}
	pending := room.PendingConnectorBuildNotice()
	if pending == nil || pending.Text != connectorchat.ConnectorBuildNotice {
		t.Fatalf("pending = %+v", pending)
	}
	if again := room.PendingConnectorBuildNotice(); again == nil {
		t.Fatal("selecting the notice drained it")
	}
	if !room.ConsumeConnectorBuildNotice(pending) || room.PendingConnectorBuildNotice() != nil || room.ConsumeConnectorBuildNotice(pending) {
		t.Fatal("the notice is not spent exactly once")
	}
	// The same session earns no second notice; the next attach starts over.
	establishWith(t, room, "different", &bodies)
	if room.PendingConnectorBuildNotice() == nil {
		t.Fatal("a new attach did not reset the notice")
	}
	stale := room.PendingConnectorBuildNotice()
	establishWith(t, room, "same", &bodies)
	if room.PendingConnectorBuildNotice() != nil || room.ConsumeConnectorBuildNotice(stale) {
		t.Fatal("a matching reattach kept or accepted a notice")
	}
	for _, state := range []string{"unknown", ""} {
		establishWith(t, room, state, &bodies)
		if room.PendingConnectorBuildNotice() != nil {
			t.Fatalf("state %q earned a notice", state)
		}
	}
}

// A notice earned by an earlier session can't be spent by, or shown for, a
// newer one.
func TestBuildNoticeOfAnOldSessionDoesNotSpendTheNewOne(t *testing.T) {
	room := newBuildRoom(t)
	var bodies []string
	establishWith(t, room, "different", &bodies)
	old := room.PendingConnectorBuildNotice()
	establishWith(t, room, "different", &bodies)
	if room.ConsumeConnectorBuildNotice(old) || room.PendingConnectorBuildNotice() == nil {
		t.Fatal("an old session's result spent the new notice")
	}
}
