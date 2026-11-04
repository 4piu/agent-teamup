//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// SCALECONN OpenCode cases (A-5, A-6): one real OpenCode process with Teamup's
// project plugin, inference served by a loopback provider (no real model call),
// as the I-3 case does.

func scaleOpenCodeProvider(t *testing.T) []string {
	t.Helper()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"input_tokens":1}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_scaleconn","type":"message","role":"assistant","model":"claude-haiku-4-5-20251001","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.kind, ev.data)
		}
	}))
	t.Cleanup(provider.Close)
	cfg, _ := json.Marshal(map[string]any{"providers": map[string]any{"owned-fixture": map[string]any{
		"name": "Owned loopback fixture", "package": "@ai-sdk/anthropic",
		"settings": map[string]any{"baseURL": provider.URL + "/v1", "apiKey": "owned-fake-only"},
		"models": map[string]any{"fixture": map[string]any{
			"modelID": "claude-haiku-4-5-20251001", "name": "Owned fixture",
			"limit":        map[string]int{"context": 200000, "output": 1000},
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}},
		}},
	}}})
	return []string{"OPENCODE_CONFIG_CONTENT=" + string(cfg)}
}

func newScaleOpenCode(t *testing.T) *ownOC {
	return newOwnOCOptions(t, ownOCOptions{env: scaleOpenCodeProvider(t), model: map[string]string{"providerID": "owned-fixture", "id": "fixture"}, normalDelay: "0"})
}

func (o *ownOC) newSession(title string) string {
	o.f.t.Helper()
	code, body := o.request("POST", "/api/session", map[string]any{"title": title, "model": map[string]string{"providerID": "owned-fixture", "id": "fixture"}, "location": map[string]string{"directory": o.f.project}})
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &created)
	if code != 200 || created.Data.ID == "" {
		o.f.t.Fatalf("fixture create native session: %d %s", code, body)
	}
	return created.Data.ID
}

func (o *ownOC) prompt(session, id, text string) {
	o.f.t.Helper()
	// prompt ids are kept in the owner's native data between runs
	id = fmt.Sprintf("%s_%d", id, time.Now().UnixNano())
	code, body := o.request("POST", "/api/session/"+session+"/prompt", map[string]any{"id": id, "text": text, "delivery": "queue", "resume": true})
	if code != 200 {
		o.f.t.Fatalf("fixture prompt %s: %d %s", session, code, body)
	}
}

func (o *ownOC) join(session, key string) string {
	o.f.t.Helper()
	joined := o.f.do("POST", "/v1/sessions/agent:join", "", protocolField(map[string]any{"adapter_id": "teamup.opencode", "adapter_version": "1", "subject_namespace": "opencode", "subject_value": session, "display_name": "OpenCode " + key, "description": "SCALECONN joined session", "idempotency_key": key}))
	var enrollment struct {
		Member struct {
			ID string `json:"id"`
		} `json:"member"`
	}
	joined.decode(o.f.t, &enrollment)
	if joined.Status != 200 || enrollment.Member.ID == "" {
		o.f.t.Fatalf("fixture enrollment: %d %s", joined.Status, joined.Body)
	}
	return enrollment.Member.ID
}

// bridges counts the Teamup bridge processes below the OpenCode process.
func (o *ownOC) bridges() int {
	entries, _ := os.ReadDir("/proc")
	parent := map[int]int{}
	cmdline := map[int]string{}
	for _, e := range entries {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(raw[strings.LastIndex(string(raw), ")")+2:]))
		var ppid int
		fmt.Sscanf(fields[1], "%d", &ppid)
		parent[pid] = ppid
		cmd, _ := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		cmdline[pid] = strings.ReplaceAll(string(cmd), "\x00", " ")
	}
	count := 0
	for pid, line := range cmdline {
		if !strings.Contains(line, "connector opencode bridge") || strings.Contains(cmdline[parent[pid]], "connector opencode bridge") {
			continue // not a bridge, or the helper of one already counted
		}
		for p, n := pid, 0; p > 1 && n < 10; p, n = parent[p], n+1 {
			if p == o.cmd.Process.Pid {
				count++
				break
			}
		}
	}
	return count
}

// A-5 (R-3): one OpenCode process; 100 sessions each get a prompt; 3 of them
// joined. A minute after the last prompt exactly 3 bridge processes run, and
// each unjoined session got its onboarding text on its first prompt only.
func TestScaleconnA5BridgesOnlyWhereNeeded(t *testing.T) {
	o := newScaleOpenCode(t)
	sessions := []string{o.session}
	for i := 1; i < 100; i++ {
		sessions = append(sessions, o.newSession(fmt.Sprintf("scaleconn %d", i)))
	}
	o.join(sessions[1], "scaleconn-join-1")
	o.join(sessions[2], "scaleconn-join-2")
	for i, session := range sessions {
		if i == 0 {
			continue // the first session was prompted by the fixture
		}
		o.prompt(session, fmt.Sprintf("msg_scaleconn_%016d", i), fmt.Sprintf("(SC-%d) say ok", i))
	}
	time.Sleep(60 * time.Second)
	if n := o.bridges(); n != 3 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d bridge processes run a minute after the last prompt, want exactly 3 (one per joined session)", n)
	}
	// onboarding text comes with an unjoined session's first prompt only
	for _, i := range []int{10, 20, 30} {
		o.prompt(sessions[i], fmt.Sprintf("msg_scaleconn_second_%09d", i), fmt.Sprintf("(SC-%d-second) say ok again", i))
	}
	time.Sleep(10 * time.Second)
	for _, i := range []int{10, 20, 30} {
		code, body := o.request("GET", "/api/session/"+sessions[i]+"/message", nil)
		var doc struct {
			Data []map[string]any `json:"data"`
		}
		if code != 200 || json.Unmarshal(body, &doc) != nil {
			t.Fatalf("fixture: read session %d: %d", i, code)
		}
		first, second := "", ""
		for _, msg := range doc.Data {
			if msg["type"] != "user" {
				continue
			}
			text := fmt.Sprint(msg["text"])
			switch {
			case strings.Contains(text, fmt.Sprintf("(SC-%d)", i)):
				first = text
			case strings.Contains(text, fmt.Sprintf("(SC-%d-second)", i)):
				second = text
			}
		}
		prompt1, prompt2 := fmt.Sprintf("(SC-%d) say ok", i), fmt.Sprintf("(SC-%d-second) say ok again", i)
		if first == "" || second == "" {
			t.Fatalf("fixture: session %d is missing a user message (first %q, second %q)", i, first, second)
		}
		if first == prompt1 || !strings.HasSuffix(first, prompt1) {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: session %d's first prompt carries no onboarding text before it: %q", i, first)
		}
		if second != prompt2 {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: session %d's second prompt carries onboarding text again: %q", i, second)
		}
	}
}

// A-6 (R-4): the joined sessions idle for low_delay_ms (60 s). No bridge runs
// after the idle bound; mail waits; a prompt in the session starts the bridge
// and the mail lands once.
func TestScaleconnA6IdleBridgesStop(t *testing.T) {
	o := newScaleOpenCode(t)
	f := o.f
	second := o.newSession("scaleconn second joined")
	o.join(second, "scaleconn-join-b")
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "0", "fetch_interval_ms", "2000", "low_delay_ms", "60000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("fixture precondition: reload: %d\n%s", code, out)
	}
	o.prompt(second, "msg_scaleconn_a6_0000000001", "(SC-A6) say ok")
	f.waitFor(30*time.Second, func() bool { return o.bridges() >= 2 }, "the joined sessions' bridges run")
	time.Sleep(60*time.Second + 20*time.Second)
	if n := o.bridges(); n != 0 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: %d bridge processes still run after the idle bound (60 s)", n)
	}
	m := f.post(f.sender(), f.channelID(o.operator), o.member, "scaleconn-a6-waiting-mail", nil)
	time.Sleep(5 * time.Second)
	if o.seen(m.ID) {
		t.Errorf("the mail was taken in while no bridge runs")
	}
	if f.member(o.operator, o.member).Presence != "offline" {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: the member shows connected with no bridge running")
	}
	o.prompt(o.session, "msg_scaleconn_a6_0000000002", "(SC-A6-wake) say ok")
	f.waitFor(30*time.Second, func() bool { return o.seen(m.ID) }, "after the prompt the bridge attaches and the mail lands")
	lands := 0
	for _, land := range o.observations("mail.land") {
		if strings.Contains(land.Frame.Payload.Prompt, "scaleconn-a6-waiting-mail") {
			lands++
		}
	}
	if lands != 1 {
		t.Errorf("the waiting mail was handed over %d times, want once", lands)
	}
}
