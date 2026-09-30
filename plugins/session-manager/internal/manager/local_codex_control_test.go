package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexdriver"
)

func TestLocalCodexControlBindsExactThreadAndServesSteerDriver(t *testing.T) {
	directory := t.TempDir()
	runtime, err := NewLocalCodexRuntime(executableFixture(t, directory, "manager"), nil)
	if err != nil {
		t.Fatal(err)
	}
	controlInterface, err := runtime.OpenControl(testBinding)
	if err != nil {
		t.Fatal(err)
	}
	control := controlInterface.(*localCodexControl)
	privateDirectory := control.directory
	t.Cleanup(func() { _ = control.Close() })

	if filepath.Dir(control.DriverPath()) != privateDirectory || filepath.Dir(control.Lifecycle().Path()) != privateDirectory {
		t.Fatalf("private endpoints do not share a directory: driver=%q lifecycle=%q", control.DriverPath(), control.Lifecycle().Path())
	}
	for _, path := range []string{control.DriverPath(), control.Lifecycle().Path()} {
		info, statErr := os.Stat(path)
		if statErr != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("endpoint %q info=%v err=%v", path, info, statErr)
		}
	}

	controller := &fakeNativeController{
		threadID: nativeThread, readStatus: "active",
		readTurns: []codex.Turn{{ID: nativeTurn, Status: "inProgress"}},
	}
	if err = control.Bind(controller, nativeThread); err != nil {
		t.Fatal(err)
	}
	if err = control.Bind(controller, nativeThread); err == nil {
		t.Fatal("control accepted a second bind")
	}

	response := executeCodexDriverRequest(t, control.DriverPath(), codexdriver.Request{
		Version: codexdriver.ProtocolVersion, MethodID: codexdriver.SteerMethodID, BindingID: testBinding,
		NativeThreadID: nativeThread, DeliveryID: "del_00000000000000000000000000", Text: "bounded correction",
	})
	if response.Outcome != "succeeded" || response.ReceiptState != "steered" || response.ActiveTurnID != nativeTurn || controller.steerCalls != 1 || controller.steerThread != nativeThread || controller.steerTurn != nativeTurn || controller.steerCorrelation != response.DeliveryID || controller.steerText != "bounded correction" {
		t.Fatalf("response=%+v controller=%+v", response, controller)
	}

	wrong := executeCodexDriverRequest(t, control.DriverPath(), codexdriver.Request{
		Version: codexdriver.ProtocolVersion, MethodID: codexdriver.SteerMethodID, BindingID: testBinding,
		NativeThreadID: nativeThread2, DeliveryID: "del_00000000000000000000000004", Text: "wrong thread",
	})
	if wrong.Outcome != "failed" || wrong.Code != "native_not_executed" || controller.steerCalls != 1 {
		t.Fatalf("wrong-thread response=%+v steer calls=%d", wrong, controller.steerCalls)
	}

	if err = control.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(privateDirectory); !os.IsNotExist(err) {
		t.Fatalf("private control directory remains after close: %v", err)
	}
}

func TestLocalCodexControlServesStartTurnOnExactBoundThread(t *testing.T) {
	directory := t.TempDir()
	runtime, err := NewLocalCodexRuntime(executableFixture(t, directory, "manager"), nil)
	if err != nil {
		t.Fatal(err)
	}
	plane, err := runtime.OpenControl(testBinding)
	if err != nil {
		t.Fatal(err)
	}
	control := plane.(*localCodexControl)
	t.Cleanup(func() { _ = control.Close() })
	native := &fakeNativeController{threadID: nativeThread, readStatus: "idle"}
	if err := control.Bind(native, nativeThread); err != nil {
		t.Fatal(err)
	}
	request := codexdriver.Request{
		Version: codexdriver.ProtocolVersion, MethodID: codexdriver.StartTurnMethodID,
		BindingID: testBinding, NativeThreadID: nativeThread,
		DeliveryID: "del_00000000000000000000000000", Text: "start managed work",
	}
	response := executeCodexDriverRequest(t, control.DriverPath(), request)
	if response.Outcome != "succeeded" || response.ReceiptState != "turn_started" || response.ActiveTurnID != nativeTurn ||
		native.onboardingCalls != 1 || native.correlation != request.DeliveryID {
		t.Fatalf("response=%+v native=%+v", response, native)
	}
	request.NativeThreadID = nativeThread2
	request.DeliveryID = "del_00000000000000000000000004"
	wrong := executeCodexDriverRequest(t, control.DriverPath(), request)
	if wrong.Outcome != "failed" || wrong.Code != "native_not_executed" || native.onboardingCalls != 1 {
		t.Fatalf("wrong response=%+v native=%+v", wrong, native)
	}
}

func TestDeferredCodexControllerCloseBeforeBindIsDefiniteNoEffect(t *testing.T) {
	deferred := newDeferredCodexController()
	deferred.Close()
	_, err := deferred.Read(context.Background(), nativeThread, true)
	controllerError, ok := codex.AsControllerError(err)
	if !ok || !controllerError.DefiniteNoEffect || controllerError.OutcomeUnknown {
		t.Fatalf("error=%+v", err)
	}
}

func executeCodexDriverRequest(t *testing.T, path string, request codexdriver.Request) codexdriver.Response {
	t.Helper()
	connection, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err = json.NewEncoder(connection).Encode(request); err != nil {
		t.Fatal(err)
	}
	var response codexdriver.Response
	if err = json.NewDecoder(bufio.NewReader(connection)).Decode(&response); err != nil {
		t.Fatal(err)
	}
	return response
}
