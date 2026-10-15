package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudedriver"
)

type fakeClaudeStreamController struct {
	sessionID string
	calls     int
	commandID string
	text      string
	done      chan struct{}
}

func (controller *fakeClaudeStreamController) Submit(_ context.Context, commandID, text string) (claude.Receipt, error) {
	controller.calls++
	controller.commandID, controller.text = commandID, text
	return claude.Receipt{MessageID: commandID, SessionID: controller.sessionID, State: "queued"}, nil
}
func (controller *fakeClaudeStreamController) WaitResult(context.Context, string) (claude.Result, error) {
	return claude.Result{}, nil
}
func (controller *fakeClaudeStreamController) Idle() bool                     { return true }
func (controller *fakeClaudeStreamController) Activity() string               { return claude.ActivityIdle }
func (controller *fakeClaudeStreamController) WaitIdle(context.Context) error { return nil }
func (controller *fakeClaudeStreamController) Runtime() claude.Runtime        { return claude.Runtime{} }
func (controller *fakeClaudeStreamController) SessionID() string              { return controller.sessionID }
func (controller *fakeClaudeStreamController) Done() <-chan struct{}          { return controller.done }
func (controller *fakeClaudeStreamController) Close(context.Context) error    { return nil }

func TestLocalClaudeControlBindsExactControllerAndServesDriver(t *testing.T) {
	runtime := NewLocalClaudeRuntime(nil)
	bindingID := "bnd_0123456789abcdef0123456789abcdef"
	sessionID := "123e4567-e89b-12d3-a456-426614174000"
	controlInterface, err := runtime.OpenControl(bindingID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	control := controlInterface.(*localClaudeControl)
	directory := control.directory
	t.Cleanup(func() { _ = control.Close() })

	if filepath.Dir(control.DriverPath()) != directory || filepath.Dir(control.Lifecycle().Path()) != directory {
		t.Fatalf("private endpoints do not share their binding directory: driver=%q lifecycle=%q", control.DriverPath(), control.Lifecycle().Path())
	}
	for _, path := range []string{control.DriverPath(), control.Lifecycle().Path()} {
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat endpoint %q: %v", path, statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("endpoint %q mode=%v", path, info.Mode().Perm())
		}
	}
	wrong := &fakeClaudeStreamController{sessionID: "22222222-2222-4222-8222-222222222222", done: make(chan struct{})}
	if err = control.Bind(wrong); err == nil {
		t.Fatal("control accepted a controller for another native session")
	}
	controller := &fakeClaudeStreamController{sessionID: sessionID, done: make(chan struct{})}
	if err = control.Bind(controller); err != nil {
		t.Fatal(err)
	}
	if err = control.Bind(controller); err == nil {
		t.Fatal("control accepted a second bind")
	}

	inputID := "inp_00000000000000000000000000"
	commandID, err := claudedriver.CommandUUID(sessionID, inputID)
	if err != nil {
		t.Fatal(err)
	}
	if commandID != "e643265a-95d9-53e8-8454-5f03168e2125" {
		t.Fatalf("input correlation changed: %s", commandID)
	}
	connection, err := net.Dial("unix", control.DriverPath())
	if err != nil {
		t.Fatal(err)
	}
	request := claudedriver.Request{
		Version: claudedriver.ProtocolVersion, BindingID: bindingID,
		NativeSessionID: sessionID, InputID: inputID,
		CommandUUID: commandID, Text: "bounded instruction",
	}
	if err = json.NewEncoder(connection).Encode(request); err != nil {
		connection.Close()
		t.Fatal(err)
	}
	var response claudedriver.Response
	if err = json.NewDecoder(bufio.NewReader(connection)).Decode(&response); err != nil {
		connection.Close()
		t.Fatal(err)
	}
	_ = connection.Close()
	if response.Outcome != "succeeded" || response.ReceiptState != "queued" || controller.calls != 1 || controller.commandID != commandID || controller.text != request.Text {
		t.Fatalf("response=%+v controller=%+v", response, controller)
	}

	if err = control.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(directory); !os.IsNotExist(err) {
		t.Fatalf("private control directory remains after close: %v", err)
	}
}

func TestDeferredClaudeControllerCloseBeforeBindIsDefiniteNoEffect(t *testing.T) {
	deferred := newDeferredClaudeController("11111111-1111-4111-8111-111111111111")
	deferred.Close()
	_, err := deferred.Submit(context.Background(), "22222222-2222-4222-8222-222222222222", "message")
	controllerError, ok := claude.AsControllerError(err)
	if !ok || !controllerError.DefiniteNoEffect || controllerError.OutcomeUnknown {
		t.Fatalf("error=%+v", err)
	}
}
