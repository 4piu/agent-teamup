package httpapi

import (
	"fmt"
	"github.com/4piu/agent-teamup/internal/activity"
	"net/http"
	"testing"
	"time"
)

func TestSeenThroughHTTP(t *testing.T) {
	f := newMailboxAPIFixture(t)
	first := admitMailboxMessage(t, f, "through-first")
	path := "/v1/members/" + f.agentMember + "/inbox:seen-through"
	body := fmt.Sprintf(`{"through_sequence":%d,"channel_id":%q}`, first.Message.AcceptedSequence, f.channelID)
	admitMailboxMessage(t, f, "through-later")
	r := f.api.request(http.MethodPost, path, body, f.agentHandle, nil)
	assertContractSchema(t, "/paths/~1v1~1members~1{member_id}~1inbox:seen-through/post/responses/200/content/application~1json/schema", r.Body.Bytes())
	if r.Code != 200 || r.Body.String() != "{\"seen\":1}\n" {
		t.Fatalf("mark=%d %s", r.Code, r.Body.String())
	}
	r = f.api.request(http.MethodPost, path, body, f.agentHandle, nil)
	if r.Code != 200 || r.Body.String() != "{\"seen\":0}\n" {
		t.Fatalf("repeat=%d %s", r.Code, r.Body.String())
	}
	if r := f.api.request(http.MethodPost, path, body, f.operator, nil); r.Code != 403 {
		t.Fatalf("other=%d %s", r.Code, r.Body.String())
	}
	for _, body := range []string{`{}`, `{"through_sequence":null}`, `{"through_sequence":-1}`, `{"through_sequence":1.5}`, `{"through_sequence":0,"extra":1}`, `{"through_sequence":0,"channel_id":"bad"}`, `{"through_sequence":0,"channel_id":""}`, `{"through_sequence":0,"channel_id":null}`} {
		if r := f.api.request(http.MethodPost, path, body, f.agentHandle, nil); r.Code != 400 {
			t.Errorf("invalid %s=%d %s", body, r.Code, r.Body.String())
		}
	}
	if r := f.api.request(http.MethodPost, path, `{"through_sequence":0,"channel_id":"chn_00000000000000000000000000"}`, f.agentHandle, nil); r.Code != 404 {
		t.Fatalf("unknown=%d %s", r.Code, r.Body.String())
	}
	ready := true
	installReadyHandler(t, f.api, &ready)
	gate := activity.New(activity.Config{IdleTimeout: time.Hour, Recheck: time.Millisecond})
	gate.SetReady()
	f.api.server.gate = gate
	before := gate.Snapshot().LastUse
	gate.BeginDrain()
	f.api.repo.BeginDrain()
	ready = false
	r = f.api.request(http.MethodPost, path, `{"through_sequence":9223372036854775807}`, f.agentHandle, map[string]string{activity.IntentHeader: activity.IntentUse})
	if r.Code != 200 || r.Body.String() != "{\"seen\":1}\n" {
		t.Fatalf("drain=%d %s", r.Code, r.Body.String())
	}
	if !gate.Snapshot().LastUse.Equal(before) {
		t.Fatal("seen-through counts as use")
	}
}
