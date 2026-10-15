package claude

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// statusDriver is a managed driver whose activity reads are scripted.
type statusDriver struct {
	fakeNativeDriver
	mu      sync.Mutex
	answers []error
	status  string
	reads   int
	// runtime and dropped are what each read reports beside the activity.
	runtime connectorchat.RuntimePatch
	dropped error
}

func (driver *statusDriver) Status(context.Context) (managedStatus, error) {
	driver.mu.Lock()
	defer driver.mu.Unlock()
	driver.reads++
	if len(driver.answers) > 0 {
		err := driver.answers[0]
		driver.answers = driver.answers[1:]
		if err != nil {
			return managedStatus{}, err
		}
	}
	now := time.Now()
	return managedStatus{Activity: localroom.AgentStatus{Status: driver.status, ObservedAt: &now}, Runtime: driver.runtime, Dropped: driver.dropped}, nil
}

func (room *fakeRoom) statusValues() []string {
	room.mu.Lock()
	defer room.mu.Unlock()
	values := make([]string, 0, len(room.statuses))
	for _, status := range room.statuses {
		values = append(values, status.Status)
	}
	return values
}

// A managed Claude room shows its controller's activity from attach on
// (owner, 2026-10-14: managed Claude only ever showed "unknown"). A failed
// read publishes nothing, so the last observation stays (spec 05), and is
// reported once; the controller's own unknown is published; the read stops
// at close.
func TestManagedClaudePublishesControllerActivity(t *testing.T) {
	room := newDeliveryRoomFor(testSessionID, "mem_claude")
	driver := &statusDriver{status: "idle", answers: []error{nil, errors.New("driver socket refused"), errors.New("driver socket refused")}}
	connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil }, driver)
	if err != nil {
		t.Fatal(err)
	}
	connector.statusEvery = 20 * time.Millisecond
	var diagnostics bytes.Buffer
	writer := &lockedWriter{writer: &diagnostics}
	connector.diagnostics = writer
	client := connectTestMCP(t, connector)
	time.Sleep(60 * time.Millisecond)
	if got := room.statusValues(); len(got) != 0 {
		t.Fatalf("status before attach: %v", got)
	}
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	// idle; two failed reads publish nothing; then busy, then the
	// controller's own unknown.
	waitFor(t, func() bool { driver.mu.Lock(); defer driver.mu.Unlock(); return driver.reads >= 3 })
	if got := room.statusValues(); strings.Contains(strings.Join(got, ","), "unknown") || got[0] != "idle" {
		t.Fatalf("failed reads replaced the last observation: %v", got)
	}
	driver.mu.Lock()
	driver.status = "busy"
	driver.mu.Unlock()
	waitFor(t, func() bool { values := room.statusValues(); return values[len(values)-1] == "busy" })
	driver.mu.Lock()
	driver.status = "unknown"
	driver.mu.Unlock()
	waitFor(t, func() bool { values := room.statusValues(); return values[len(values)-1] == "unknown" })
	writer.mu.Lock()
	text := diagnostics.String()
	writer.mu.Unlock()
	if strings.Count(text, "managed Claude status unavailable") != 1 {
		t.Fatalf("diagnostics = %q, want the repeated failure reported once", text)
	}
	if err := connector.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	driver.mu.Lock()
	reads := driver.reads
	driver.mu.Unlock()
	published := len(room.statusValues())
	time.Sleep(200 * time.Millisecond)
	driver.mu.Lock()
	defer driver.mu.Unlock()
	if driver.reads != reads || len(room.statusValues()) != published {
		t.Fatalf("status kept running after close: reads %d→%d, published %d→%d", reads, driver.reads, published, len(room.statusValues()))
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A BYOC connector has hooks and no managed driver, so it starts no read.
func TestBYOCHasNoManagedStatusRead(t *testing.T) {
	if _, ok := any(&CompatibilityDriver{}).(statusSource); ok {
		t.Fatal("the BYOC wake driver must not read managed status")
	}
	if _, ok := any(&DriverClient{}).(statusSource); !ok {
		t.Fatal("the managed driver client must read status")
	}
}

type lockedWriter struct {
	mu     sync.Mutex
	writer *bytes.Buffer
}

func (writer *lockedWriter) Write(data []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.writer.Write(data)
}

// gatedStatusDriver holds each status read until the test releases it.
type gatedStatusDriver struct {
	fakeNativeDriver
	entered chan struct{}
	release chan struct{}
}

func (driver *gatedStatusDriver) Status(context.Context) (managedStatus, error) {
	driver.entered <- struct{}{}
	<-driver.release
	now := time.Now()
	return managedStatus{Activity: localroom.AgentStatus{Status: "busy", ObservedAt: &now}}, nil
}

// A read in flight while its room is retired or replaced never publishes to
// either room once it returns (review of f624930). The cut is after the
// connector dropped the room and before the delivery context is cancelled,
// where only the room-currency check guards publication.
func TestManagedStatusReadInFlightAtDetachPublishesNothing(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "retired", true: "replaced"}[replace], func(t *testing.T) {
			old := newDeliveryRoomFor(testSessionID, "mem_claude")
			replacement := newDeliveryRoomFor(testSessionID, "mem_claude")
			connector, err := NewManagedConnectorWithDriver(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return old, nil }, &fakeNativeDriver{})
			if err != nil {
				t.Fatal(err)
			}
			connector.mu.Lock()
			connector.room = old
			connector.mu.Unlock()
			driver := &gatedStatusDriver{entered: make(chan struct{}), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			exited := make(chan struct{})
			go func() {
				defer close(exited)
				connector.followManagedStatus(ctx, old, driver)
			}()
			<-driver.entered
			connector.mu.Lock()
			if replace {
				connector.room = replacement
			} else {
				connector.room = nil
			}
			connector.mu.Unlock()
			close(driver.release)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("the status read kept running after its room was dropped")
			}
			if got := old.statusValues(); len(got) != 0 {
				t.Fatalf("old room got %v", got)
			}
			if got := replacement.statusValues(); len(got) != 0 {
				t.Fatalf("replacement room got %v", got)
			}
		})
	}
}
