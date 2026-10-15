package codexdriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

type runtimeController struct {
	*fakeController
	observation codex.RuntimeObservation
	runtimeErr  error
}

func (c *runtimeController) RuntimeObservation(context.Context, string) (codex.RuntimeObservation, error) {
	return c.observation.Clone(), c.runtimeErr
}
func runtimeFixture() codex.RuntimeObservation {
	return codex.RuntimeObservation{Plan: &codex.RuntimePlan{Name: "pro", ObservedAt: time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC), Source: "codex.app_server.account_updated"}}
}

func TestRuntimeStatusActivityFailureIsIndependent(t *testing.T) {
	control := &runtimeController{fakeController: successfulController(), observation: runtimeFixture()}
	driver, err := New(testBinding, control)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Version: ProtocolVersion, MethodID: StatusMethodID, BindingID: testBinding, NativeThreadID: testThread}
	control.readErr = errors.New("activity unavailable")
	response := driver.Execute(context.Background(), request)
	if response.Status != "unknown" || response.ObservedAt != "" || response.Runtime == nil || response.Runtime.Plan.Name != "pro" {
		t.Fatalf("response=%+v", response)
	}
	control.readErr = nil
	control.runtimeErr = errors.New("telemetry unavailable")
	response = driver.Execute(context.Background(), request)
	if response.Status != "busy" || response.Runtime != nil || control.steerCalls != 0 || control.startCalls != 0 {
		t.Fatalf("activity suppressed: %+v", response)
	}
	request.Version = 3
	if response = driver.Execute(context.Background(), request); response.Outcome != "failed" {
		t.Fatal("old wire accepted")
	}
}

// This oracle uses the actual driver envelope, not the controller's sizing DTO.
func TestRuntimeCompleteEncodedEnvelopeBoundary(t *testing.T) {
	runtime := runtimeFixture()
	label := "x"
	for i := 0; i < 60; i++ {
		runtime.Limits = append(runtime.Limits, codex.RuntimeLimitWindow{BucketID: fmt.Sprintf("b%03d", i), BucketLabel: &label, Slot: "primary", Kind: "five_hour", WindowMinutes: 300, ObservedAt: runtime.Plan.ObservedAt, Source: "codex.app_server.account_rate_limits_updated"})
	}
	response := Response{Version: ProtocolVersion, NativeThreadID: testThread, Outcome: "succeeded", Status: "busy", ObservedAt: "9999-12-31T23:59:59.999999999Z", Runtime: &runtime}
	size := func() int {
		b, e := json.Marshal(response)
		if e != nil {
			t.Fatal(e)
		}
		return len(b) + 1
	}
	for i := range runtime.Limits {
		needed := maximumFrame - size()
		if needed <= 0 {
			break
		}
		if needed > 255 {
			needed = 255
		}
		s := strings.Repeat("x", 1+needed)
		runtime.Limits[i].BucketLabel = &s
	}
	if size() != maximumFrame || !codex.RuntimeStatusFits(runtime) {
		t.Fatalf("exact boundary size=%d fits=%v", size(), codex.RuntimeStatusFits(runtime))
	}
	index := len(runtime.Limits) - 1
	s := *runtime.Limits[index].BucketLabel + "x"
	runtime.Limits[index].BucketLabel = &s
	if size() != maximumFrame+1 || codex.RuntimeStatusFits(runtime) {
		t.Fatalf("over boundary size=%d", size())
	}
}
