package codex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const managedRuntimeAt = "2026-10-15T12:00:00Z"
const managedPlanJSON = `{"name":"pro","observed_at":"2026-10-15T12:00:00Z","source":"codex.app_server.account_updated"}`

func managedWindowJSON(bucket, slot string, percent string) string {
	kind, minutes := "five_hour", 300
	if slot == "secondary" {
		kind, minutes = "weekly", 10080
	}
	return fmt.Sprintf(`{"bucket_id":%q,"bucket_label":null,"slot":%q,"kind":%q,"window_minutes":%d,"used_percent":%s,"resets_at":"1970-01-01T00:00:00Z","observed_at":%q,"source":"codex.app_server.account_rate_limits_updated"}`, bucket, slot, kind, minutes, percent, managedRuntimeAt)
}
func TestManagedRuntimeZeroAndSameBucketTwoWindows(t *testing.T) {
	raw := `{"plan":` + managedPlanJSON + `,"limits":[` + managedWindowJSON("codex", "secondary", "90") + `,` + managedWindowJSON("codex", "primary", "0") + `]}`
	patch, err := decodeManagedRuntime([]byte(raw))
	if err != nil || patch.Plan == nil || len(patch.Limits) != 2 {
		t.Fatalf("patch=%+v err=%v", patch, err)
	}
	p, s := patch.Limits[0], patch.Limits[1]
	if p.BucketID != s.BucketID || p.Slot != "primary" || s.Slot != "secondary" || p.UsedPercent != 0 || p.ResetsAt.Unix() != 0 || p.Kind != "five_hour" || s.Kind != "weekly" {
		t.Fatalf("patch=%+v", patch)
	}
}
func TestManagedRuntimeRawIsolationAndPresence(t *testing.T) {
	good := managedWindowJSON("codex", "secondary", "0")
	for name, raw := range map[string]string{
		"null percent":     strings.Replace(managedWindowJSON("codex", "primary", "0"), `"used_percent":0`, `"used_percent":null`, 1),
		"missing percent":  strings.Replace(managedWindowJSON("codex", "primary", "0"), `"used_percent":0,`, "", 1),
		"null required":    strings.Replace(managedWindowJSON("codex", "primary", "0"), `"window_minutes":300`, `"window_minutes":null`, 1),
		"missing nullable": strings.Replace(managedWindowJSON("codex", "primary", "0"), `"bucket_label":null,`, "", 1),
		"duplicate field":  strings.Replace(managedWindowJSON("codex", "primary", "0"), `"bucket_label":null`, `"bucket_label":null,"bucket_label":null`, 1),
		"unknown field":    strings.Replace(managedWindowJSON("codex", "primary", "0"), `"bucket_label":null`, `"bucket_label":null,"extra":0`, 1),
		"overflow":         managedWindowJSON("codex", "primary", "1e999"),
		"wrong type":       managedWindowJSON("codex", "primary", "false"),
		"negative":         managedWindowJSON("codex", "primary", "-1"),
		"excess":           managedWindowJSON("codex", "primary", "101"),
		"null row":         "null",
	} {
		t.Run(name, func(t *testing.T) {
			p, e := decodeManagedRuntime([]byte(`{"limits":[` + raw + `,` + good + `],"plan":` + managedPlanJSON + `}`))
			if e == nil || len(p.Limits) != 1 || p.Limits[0].Slot != "secondary" || p.Plan == nil {
				t.Fatalf("patch=%+v err=%v", p, e)
			}
		})
	}
	for _, raw := range []string{`null`, `[]`, `{"plan":null}`, `{"limits":null}`, `{"limits":false}`, `{"plan":` + managedPlanJSON + `,"plan":` + managedPlanJSON + `}`} {
		_, e := decodeManagedRuntime([]byte(raw))
		if e == nil {
			t.Fatalf("malformed telemetry accepted: %s", raw)
		}
	}
	for _, raw := range []string{"", `{}`, `{"limits":[]}`} {
		p, e := decodeManagedRuntime([]byte(raw))
		if e != nil || !p.Empty() {
			t.Fatalf("absence not noop: %s", raw)
		}
	}
	p, e := decodeManagedRuntime([]byte(`{"limits":[` + good + `,` + strings.Replace(good, `"used_percent":0`, `"used_percent":null`, 1) + `,` + managedWindowJSON("other", "primary", "0") + `],"unsupported":0,"plan":` + managedPlanJSON + `}`))
	if e == nil || len(p.Limits) != 1 || p.Limits[0].BucketID != "other" || p.Plan == nil {
		t.Fatal("duplicate pair did not isolate all ambiguous rows")
	}
}
func TestManagedRuntimeRuneLimitsAndNoCountCap(t *testing.T) {
	for _, n := range []int{128, 129} {
		p, e := decodeManagedRuntime([]byte(`{"limits":[` + managedWindowJSON(strings.Repeat("界", n), "primary", "0") + `]}`))
		if (e == nil && len(p.Limits) == 1) != (n == 128) {
			t.Fatalf("rune bucket bound %d", n)
		}
	}
	rows := make([]string, 70)
	for i := range rows {
		rows[i] = managedWindowJSON(fmt.Sprintf("b%03d", i), "primary", "0")
	}
	p, e := decodeManagedRuntime([]byte(`{"limits":[` + strings.Join(rows, ",") + `]}`))
	if e != nil || len(p.Limits) != 70 {
		t.Fatalf("count cap: %d %v", len(p.Limits), e)
	}
}
func TestManagedRuntimeStrictMethodVersionAndFrame(t *testing.T) {
	response := ManagedDriverResponse{Version: managedDriverProtocolVersion, NativeThreadID: testThreadID, Outcome: "succeeded", Status: "unknown", Runtime: json.RawMessage(`null`)}
	if err := validateManagedDriverResponse(response, "codex/status", "", testThreadID); err != nil {
		t.Fatal("runtime rejected activity envelope")
	}
	for _, method := range []string{SteerMethodID, StartTurnMethodID, "codex/managed-context"} {
		if err := validateManagedDriverResponse(response, method, "", testThreadID); err == nil {
			t.Fatalf("runtime allowed on %s", method)
		}
	}
	response.Version = 3
	if err := validateManagedDriverResponse(response, "codex/status", "", testThreadID); err == nil {
		t.Fatal("old wire accepted")
	}
	base := `{"version":4,"native_thread_id":"` + testThreadID + `","outcome":"succeeded","status":"unknown","runtime":{}}`
	for _, size := range []int{managedDriverMaximumFrame, managedDriverMaximumFrame + 1} {
		frame := base + strings.Repeat(" ", size-len(base)-1) + "\n"
		var got ManagedDriverResponse
		err := readManagedDriverFrame(bufio.NewReaderSize(strings.NewReader(frame), managedDriverMaximumFrame+1), &got)
		if (err == nil) != (size == managedDriverMaximumFrame) {
			t.Fatalf("frame size %d err=%v", size, err)
		}
	}
	duplicate := strings.Replace(base, `"version":4`, `"version":4,"version":4`, 1) + "\n"
	var got ManagedDriverResponse
	if err := readManagedDriverFrame(bufio.NewReader(strings.NewReader(duplicate)), &got); err == nil {
		t.Fatal("duplicate envelope accepted")
	}
}

func TestManagedStatusCarriesOnlyBusyActiveTurn(t *testing.T) {
	response := ManagedDriverResponse{Version: managedDriverProtocolVersion, NativeThreadID: testThreadID, Outcome: "succeeded", Status: "busy", ObservedAt: managedRuntimeAt, ActiveTurnID: testTurnID}
	if err := validateManagedDriverResponse(response, "codex/status", "", testThreadID); err != nil {
		t.Fatalf("busy status rejected active-turn fence: %v", err)
	}
	response.ActiveTurnID = ""
	if err := validateManagedDriverResponse(response, "codex/status", "", testThreadID); err == nil {
		t.Fatal("busy status without an active turn was accepted")
	}
	response.ActiveTurnID, response.Status = testTurnID, "idle"
	if err := validateManagedDriverResponse(response, "codex/status", "", testThreadID); err == nil {
		t.Fatal("idle status with an active turn was accepted")
	}
}
