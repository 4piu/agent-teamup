package claudedriver

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

var goldenAt = time.Date(2026, 10, 15, 12, 0, 0, 123456789, time.UTC)

func goldenObservation() claude.Runtime {
	window := int64(200000)
	return claude.Runtime{
		Harness: &claude.RuntimeText{Value: "2.1.288", ObservedAt: goldenAt},
		Model:   &claude.RuntimeText{Value: "claude-haiku-4-5-20251001", ObservedAt: goldenAt.Add(time.Second)},
		Context: &claude.RuntimeContext{Model: "claude-haiku-4-5-20251001", UsedTokens: 44406, UsedAt: goldenAt.Add(time.Second),
			WindowTokens: &window, WindowAt: goldenAt.Add(2 * time.Second)},
		Cost: &claude.RuntimeCost{USD: 0.024095199999999997, ObservedAt: goldenAt.Add(2 * time.Second)},
	}
}

// The status response carries the stream's runtime, and none when the
// stream reported nothing.
func TestStatusCarriesTheStreamRuntime(t *testing.T) {
	control := &fakeController{activity: claude.ActivityIdle}
	server := listenTestServer(t, newTestDriver(t, control))
	request := Request{Version: ProtocolVersion, Method: MethodStatus, BindingID: testBinding, NativeSessionID: testSession}
	if response := roundTrip(t, server.Path(), request); response.Runtime != nil {
		t.Fatalf("an empty observation produced a runtime: %+v", response.Runtime)
	}
	control.mu.Lock()
	control.runtime = goldenObservation()
	control.mu.Unlock()
	response := roundTrip(t, server.Path(), request)
	want := RuntimeFrom(goldenObservation())
	got, _ := json.Marshal(response.Runtime)
	expected, _ := json.Marshal(want)
	if response.Status != claude.ActivityIdle || !bytes.Equal(got, expected) {
		t.Fatalf("runtime = %s, want %s", got, expected)
	}
	// Only the status method answers with a runtime.
	if response.Runtime.Model.Effort != nil || response.Runtime.Context.ObservedAt != goldenAt.Add(2*time.Second) {
		t.Fatalf("model effort or context time: %+v %+v", response.Runtime.Model, response.Runtime.Context)
	}
}

// The largest valid runtime with the largest status still fits the
// existing 24 KiB frame; anything larger is sent without its runtime.
func TestStatusRuntimeFitsTheFrame(t *testing.T) {
	// The stream's strings are at most 128 runes, core's rule; a control
	// rune is the worst JSON case, escaped as six bytes (\u00XX).
	maximum := strings.Repeat("\x01", 128)
	window := int64(math.MaxInt64)
	late := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("", -(23*3600+59*60)))
	observed := claude.Runtime{
		Harness: &claude.RuntimeText{Value: maximum, ObservedAt: late},
		Model:   &claude.RuntimeText{Value: maximum, ObservedAt: late},
		Context: &claude.RuntimeContext{Model: maximum, UsedTokens: math.MaxInt64, UsedAt: late, WindowTokens: &window, WindowAt: late},
		Cost:    &claude.RuntimeCost{USD: math.MaxFloat64, ObservedAt: late},
	}
	session := strings.Repeat("f", len(testSession))
	response := statusResponse(session, claude.ActivityUnknown, late.Format(time.RFC3339Nano), RuntimeFrom(observed))
	data, err := json.Marshal(response)
	if escaped, _ := json.Marshal(maximum); len(escaped) != 2+6*128 {
		t.Fatalf("the worst-case string encodes as %d bytes", len(escaped))
	}
	if err != nil || response.Runtime == nil || len(data)+1 > maximumFrame {
		t.Fatalf("maximal status is %d bytes (frame %d), runtime kept %v, err %v", len(data)+1, maximumFrame, response.Runtime != nil, err)
	}
	oversized := observed
	oversized.Model = &claude.RuntimeText{Value: strings.Repeat("m", maximumFrame), ObservedAt: late}
	if response := statusResponse(session, claude.ActivityBusy, late.Format(time.RFC3339Nano), RuntimeFrom(oversized)); response.Runtime != nil || response.Status != claude.ActivityBusy {
		t.Fatalf("an oversized runtime was sent: %+v", response)
	}
}

// The golden status response is byte-identical to core's copy; core
// decodes the same file into the expected runtime patch.
func TestStatusRuntimeGoldenEncoding(t *testing.T) {
	encoded, err := json.Marshal(statusResponse(testSession, claude.ActivityIdle, goldenAt.Format(time.RFC3339Nano), RuntimeFrom(goldenObservation())))
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile(filepath.Join("testdata", "status-runtime.golden.json"))
	if err != nil || !bytes.Equal(bytes.TrimSuffix(golden, []byte("\n")), encoded) {
		t.Fatalf("encoding differs from the golden file (%v):\n%s\n%s", err, encoded, golden)
	}
}
