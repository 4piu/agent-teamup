//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// I-3: the native app owns the busy state. A loopback Anthropic-compatible
// provider holds a real execution open; no signal or native prompt is faked.
// Only inference is controlled, so these are not live-model results.
func TestIntegrationOpenCodeOwnI3Busy(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	var calls atomic.Int32
	var metadataMu sync.Mutex
	var metadata []map[string]any
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &req)
		metadataMu.Lock()
		metadata = append(metadata, map[string]any{"path": r.URL.Path, "model": req.Model, "request_bytes": len(raw), "time_ns": time.Now().UnixNano()})
		metadataMu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":1}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/messages") || calls.Add(1) > 6 {
			http.Error(w, "fixture unexpected inference request", http.StatusBadRequest)
			return
		}
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_ownedfixture","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Owned fixture complete."}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
		}
	}))
	t.Cleanup(func() { released.Do(func() { close(release) }); provider.Close() })
	cfg, _ := json.Marshal(map[string]any{"providers": map[string]any{"owned-fixture": map[string]any{
		"name": "Owned loopback fixture", "package": "@ai-sdk/anthropic",
		"settings": map[string]any{"baseURL": provider.URL + "/v1", "apiKey": "owned-fake-only"},
		"models": map[string]any{"fixture": map[string]any{
			"modelID": "claude-haiku-4-5-20251001", "name": "Owned fixture",
			"limit":        map[string]int{"context": 200000, "output": 1000},
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}},
		}},
	}}})
	// D-2/D-3 configure a due landing immediately. The native queue bypasses
	// the busy gate, not a person's independently configured mail delay.
	o := newOwnOCOptions(t, ownOCOptions{env: []string{"OPENCODE_CONFIG_CONTENT=" + string(cfg)}, model: map[string]string{"providerID": "owned-fixture", "id": "fixture"}, normalDelay: "0"})
	f := o.f
	t.Cleanup(func() {
		metadataMu.Lock()
		defer metadataMu.Unlock()
		b, _ := json.MarshalIndent(map[string]any{"requests": metadata, "real_model_calls": 0, "sessions": 1, "provider_url": provider.URL}, "", "  ")
		_ = os.WriteFile(filepath.Join(f.root, "controlled-provider.json"), b, 0600)
	})
	code, body := o.request("POST", "/api/session/"+o.session+"/prompt", map[string]any{"id": "msg_integration_busy000000000", "text": "Wait for the owned fixture response.", "delivery": "queue", "resume": true})
	if code != 200 {
		t.Fatalf("fixture native execution start: %d %s", code, body)
	}
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("fixture native execution did not reach the loopback provider")
	}
	f.waitFor(5*time.Second, func() bool {
		for _, signal := range o.observations("session.signal") {
			if signal.Frame.Payload.Kind == "working" {
				return true
			}
		}
		return false
	}, "native execution emits working, without a fabricated busy signal")
	person, channel := f.sender(), f.channelID(o.operator)
	for index, c := range []struct{ marker, priority, delivery string }{{"i3-normal-busy", "normal", "queue"}, {"i3-urgent-busy", "urgent", "steer"}} {
		start := time.Now()
		m, err := f.postPriority(person, channel, o.member, c.marker, nil, c.priority)
		if err != nil {
			t.Fatal(err)
		}
		f.waitFor(3*time.Second, func() bool { return len(o.observations("mail.land_result")) >= index+1 }, "busy mail accepted by actual native inbox")
		lands, results := o.observations("mail.land"), o.observations("mail.land_result")
		if len(lands) != index+1 || len(results) != index+1 {
			t.Fatalf("busy handover count: %d lands/%d results", len(lands), len(results))
		}
		land, result := lands[index], results[index]
		elapsed := time.Unix(0, land.Time).Sub(start)
		if elapsed < 0 || elapsed > time.Second {
			t.Errorf("busy %s delay=%s, want within1s", c.priority, elapsed)
		}
		if land.Frame.Payload.Delivery != c.delivery || !strings.Contains(land.Frame.Payload.Prompt, c.marker) || result.Frame.Payload.Outcome != "accepted" || result.Frame.Payload.BatchID != land.Frame.Payload.BatchID {
			t.Fatalf("busy delivery/result mismatch: %+v %+v", land, result)
		}
		o.assertItemDelivery(land.Frame.Payload.BatchID, land.Frame.Payload.Prompt, c.delivery)
		f.waitFor(3*time.Second, func() bool { return o.seen(m.ID) }, "native acceptance records Seen without acknowledgement")
		t.Logf("I-3 %s while real execution blocked: delivery%s delay%s one actual native item; accepted/Seen/noack", c.priority, c.delivery, elapsed)
	}
	code, body = o.request("POST", "/api/session/"+o.session+"/interrupt", nil)
	if code != 200 {
		t.Fatalf("owned native execution cleanup: %d %s", code, body)
	}
	released.Do(func() { close(release) })
	t.Logf("I-3 one owned native session; loopback inference requests%d, real model calls0", calls.Load())
}
