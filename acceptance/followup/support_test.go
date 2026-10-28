//go:build acceptance

package followup

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	_ "modernc.org/sqlite"
)

var connectionIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func randomHex32() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// tabSession is one operator bootstrap carrying a client and a tab (A2 item 1, A3 Q1).
type tabSession struct {
	Result       apiResult
	Handle       string
	ConnectionID string
	Protocol     int
}

func (f *fixture) tabBootstrap(client string, tab any) tabSession {
	f.t.Helper()
	body := protocolField(map[string]any{"attach_human": true, "client": client})
	if tab != nil {
		body["tab"] = tab
	}
	if s, ok := tab.(missing); ok && bool(s) {
		delete(body, "tab")
	}
	r := f.do(http.MethodPost, "/v1/sessions/operator", "", body)
	var parsed struct {
		Handle       string `json:"session_handle"`
		ConnectionID string `json:"connection_id"`
		Protocol     int    `json:"connector_protocol"`
		Session      struct {
			ConnectionID string `json:"connection_id"`
		} `json:"session"`
	}
	_ = json.Unmarshal(r.Body, &parsed)
	s := tabSession{Result: r, Handle: parsed.Handle, ConnectionID: parsed.ConnectionID, Protocol: parsed.Protocol}
	if s.ConnectionID == "" {
		s.ConnectionID = parsed.Session.ConnectionID
	}
	return s
}

// missing marks "send no tab field at all".
type missing bool

func (f *fixture) heartbeat(handle string) apiResult {
	f.t.Helper()
	return f.do(http.MethodPost, "/v1/session:heartbeat", handle, nil)
}

// humanID is the person's member id as listed by the room.
func (f *fixture) humanID(handle string) string {
	f.t.Helper()
	for _, m := range f.members(handle) {
		if m.Kind == "human" {
			return m.ID
		}
	}
	f.t.Fatal("room lists no human member")
	return ""
}

// offlineEventFor is true when a live.member frame reads offline for member
// (A4: the event is SSE live.member with data.id and data.presence).
func offlineEventFor(l *ledger, member string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, fr := range l.frames {
		if fr.Event != "live.member" {
			continue
		}
		var m struct {
			ID       string `json:"id"`
			Presence string `json:"presence"`
		}
		if json.Unmarshal([]byte(fr.Data), &m) == nil && m.ID == member && m.Presence == "offline" {
			return true
		}
	}
	return false
}

// streamHasReplacedEvent requires the stream's last decoded event to be
// connection.closed with reason replaced (P3 A9).
func streamHasReplacedEvent(l *ledger) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.frames) - 1; i >= 0; i-- {
		var ev struct{ Type, Reason string }
		if l.frames[i].Data == "" || json.Unmarshal([]byte(l.frames[i].Data), &ev) != nil {
			continue
		}
		return ev.Type == "connection.closed" && ev.Reason == "replaced"
	}
	return false
}
