//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

// every refusal as today. Five session states times four
// operations; a pair with no meaning (a person's operation with an agent handle,
// an agent's with a person's, a person dismissed) is not run. Each cell is the
// HTTP status and error code. currentSettingsT3Base is the base table, recorded at
// 6add2d78 before the change (see logs/current-settings/theo/base-t3.log) and pinned here.
//
// States: expired (connection_timeout_ms 10000, the minimum, set before the room
// restarts; the handle then goes 11 s without a heartbeat), closed (the session's
// own close), replaced (a newer sign-in), other server (a handle from before a
// room restart), dismissed (the member dismissed while the handle is held).
// Operations: send (authorizeMessageSender); POST /v1/channels by a coordinator
// agent (authorizeRoomAdmin); plugin enable by a person (authorizeOperator); a
// service command through the fixture service (authorizeServiceCommandCaller).

var currentSettingsT3Base = map[string]string{
	"agent/channel/closed":            "401 unauthenticated",
	"agent/channel/dismissed":         "401 unauthenticated",
	"agent/channel/expired":           "401 unauthenticated",
	"agent/channel/other":             "401 unauthenticated",
	"agent/channel/replaced":          "401 replaced",
	"agent/send/closed":               "401 unauthenticated",
	"agent/send/dismissed":            "401 unauthenticated",
	"agent/send/expired":              "401 unauthenticated",
	"agent/send/other":                "401 unauthenticated",
	"agent/send/replaced":             "401 replaced",
	"person/plugin-enable/closed":     "401 unauthenticated",
	"person/plugin-enable/expired":    "401 unauthenticated",
	"person/plugin-enable/other":      "401 unauthenticated",
	"person/plugin-enable/replaced":   "401 replaced",
	"person/service-command/closed":   "401 unauthenticated",
	"person/service-command/expired":  "401 unauthenticated",
	"person/service-command/other":    "401 unauthenticated",
	"person/service-command/replaced": "401 replaced",
}

type currentSettingsOp struct {
	name string
	call func(h string) (int, []byte)
}

func currentSettingsCode(status int, body []byte) string {
	var doc struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &doc)
	return fmt.Sprintf("%d %s", status, doc.Error.Code)
}

func TestCurrentSettingsEveryRefusalAsToday(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	f.setConnectionTimeout(op, 10000)
	f.restart()
	op = f.operator()
	stopOp := f.keepAlive(op)
	defer stopOp()
	h := f.installFakeHost("fu.plain", "Plain Service")
	human := f.sender()
	stopHuman := f.keepAlive(human)
	defer stopHuman()
	ch := f.channelID(human)
	to := f.humanID(human)

	coordinator := func(name string) liveActor {
		a := f.liveActor(name)
		m := f.currentSettingsMember(op, a.id)
		r := f.liveJSON("PUT", "/v1/members/"+a.id+"/profile", op, map[string]any{"expected_revision": m.Revision, "profile": "coordinator"})
		liveSetupCheck(t, r, 200, "")
		return a
	}
	agents := map[string]liveActor{}
	for _, st := range []string{"expired", "closed", "replaced", "dismissed", "other"} {
		agents[st] = coordinator("replaced-settings-" + st)
	}
	tab := func() tabSession {
		s := f.tabBootstrap(randomHex32(), randomHex32())
		if s.Handle == "" {
			t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: tab: %d %s", s.Result.Status, s.Result.Body)
		}
		return s
	}
	agentOps := []currentSettingsOp{
		{"send", func(h string) (int, []byte) {
			r := f.liveJSON("POST", "/v1/messages", h, map[string]any{"channel_id": ch, "recipient_member_ids": []string{to}, "priority": "normal", "content": map[string]any{"format": "text/plain", "text": "t3"}})
			return r.status, r.body
		}},
		{"channel", func(h string) (int, []byte) {
			r := f.liveJSON("POST", "/v1/channels", h, map[string]any{"name": "replaced-settings-" + randomHex32()[:8]})
			return r.status, r.body
		}},
	}
	personOps := []currentSettingsOp{
		{"plugin-enable", func(hd string) (int, []byte) {
			r := f.do(http.MethodPut, "/v1/plugins/fu.plain/enablement", hd, map[string]any{"expected_revision": 0})
			return r.Status, r.Body
		}},
		{"service-command", func(hd string) (int, []byte) {
			r := f.do(http.MethodPost, "/v1/services/"+h.serviceID+"/commands", hd, map[string]any{"operation_id": "fixture.resource.read", "operation_version": 1, "arguments": map[string]any{"resource_id": "item_1"}})
			return r.Status, r.Body
		}},
	}
	got := map[string]string{}
	run := func(kind, state string, ops []currentSettingsOp, handle string) {
		for _, o := range ops {
			s, b := o.call(handle)
			got[kind+"/"+o.name+"/"+state] = currentSettingsCode(s, b)
		}
	}
	// Handles that expire or that a restart will end are made first; the ones whose
	// session ends by an action are exercised right after that action, before the
	// room forgets the ended session.
	expiredAgent, expiredPerson, otherAgent := agents["expired"].handle, tab().Handle, agents["other"].handle
	stopOther := f.keepAlive(otherAgent) // the other-server handle stays valid until the restart
	// closed
	if r := f.do(http.MethodDelete, "/v1/session", agents["closed"].handle, nil); r.Status >= 300 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: close: %d %s", r.Status, r.Body)
	}
	run("agent", "closed", agentOps, agents["closed"].handle)
	closedTab := tab()
	if r := f.do(http.MethodDelete, "/v1/session", closedTab.Handle, nil); r.Status >= 300 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: close tab: %d %s", r.Status, r.Body)
	}
	run("person", "closed", personOps, closedTab.Handle)
	// replaced
	oldAgent := agents["replaced"].handle
	f.connect("replaced-settings-replaced", "replaced-settings-replaced", nil)
	run("agent", "replaced", agentOps, oldAgent)
	client, tabID := randomHex32(), randomHex32()
	rep := f.tabBootstrap(client, tabID)
	if again := f.tabBootstrap(client, tabID); again.Handle == "" || rep.Handle == "" {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: replacing tab: %d %s", again.Result.Status, again.Result.Body)
	}
	run("person", "replaced", personOps, rep.Handle)
	// dismissed
	dm := f.currentSettingsMember(op, agents["dismissed"].id)
	dr := f.liveJSON("POST", "/v1/members/"+dm.ID+":dismiss", op, map[string]any{"expected_revision": dm.Revision, "confirm": true, "options": map[string]any{"delete_native_session": false}, "idempotency_key": "replaced-settings-dismiss"})
	if dr.status != 200 && dr.status != 202 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: dismissal: %d %s", dr.status, dr.body)
	}
	run("agent", "dismissed", agentOps, agents["dismissed"].handle)
	// expired: handles nobody heartbeated for 11 s (the lease is 10 s)
	time.Sleep(11 * time.Second)
	run("agent", "expired", agentOps, expiredAgent)
	run("person", "expired", personOps, expiredPerson)
	// other server: handles from before a room restart (made just now, within their lease)
	otherPerson := tab().Handle
	stopOther()
	f.restart()
	run("agent", "other", agentOps, otherAgent)
	run("person", "other", personOps, otherPerson)

	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var table strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&table, "\t%q: %q,\n", k, got[k])
	}
	t.Logf("table (status code) as run:\n%s", table.String())
	if len(currentSettingsT3Base) == 0 {
		t.Fatalf("CURRENT_SETTINGS_SETUP_FAILURE: the base table is not pinned yet; record it from the base run above")
	}
	for _, k := range keys {
		if want, ok := currentSettingsT3Base[k]; !ok {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: %s is not in the pinned base table (got %s)", k, got[k])
		} else if got[k] != want {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: %s = %s, the base returns %s", k, got[k], want)
		}
	}
	for k := range currentSettingsT3Base {
		if _, ok := got[k]; !ok {
			t.Errorf("CURRENT_SETTINGS_PRODUCT_FAILURE: pinned cell %s was not run", k)
		}
	}
}
