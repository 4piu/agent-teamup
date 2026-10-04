package copilotbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

type statusPromptController struct {
	idle    bool
	done    chan struct{}
	faulted chan struct{}
}

func (*statusPromptController) Prompt(context.Context, string, string) (copilotacp.PromptResult, error) {
	return copilotacp.PromptResult{}, nil
}
func (controller *statusPromptController) Idle() bool               { return controller.idle }
func (controller *statusPromptController) Done() <-chan struct{}    { return controller.done }
func (controller *statusPromptController) Faulted() <-chan struct{} { return controller.faulted }

type statusFrameBuffer struct{ bytes.Buffer }

func (*statusFrameBuffer) Close() error { return nil }

func TestBridgeNativeStatusDoesNotPublishIdleAfterTransportFault(t *testing.T) {
	for _, scenario := range []struct {
		name, status        string
		idle, fault, exited bool
	}{
		{name: "healthy idle", status: "idle", idle: true},
		{name: "retained task", status: "busy"},
		{name: "fault overrides local idle", status: "unknown", idle: true, fault: true},
		{name: "exit overrides local idle", status: "unknown", idle: true, exited: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			controller := &statusPromptController{idle: scenario.idle, done: make(chan struct{}), faulted: make(chan struct{})}
			if scenario.fault {
				close(controller.faulted)
			}
			if scenario.exited {
				close(controller.done)
			}
			output := &statusFrameBuffer{}
			bridge := &Bridge{controller: controller, holdInput: output}
			if err := bridge.publishNativeStatus(); err != nil {
				t.Fatal(err)
			}
			var frame streamFrame
			if err := json.Unmarshal(output.Bytes(), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Kind != "native_status" || frame.Status != scenario.status || (frame.ObservedAt == "") != (scenario.status == "unknown") {
				t.Fatalf("native status=%+v", frame)
			}
		})
	}
}
