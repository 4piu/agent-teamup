package nativeprocess

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestDarwinObserverIdentityAndTermination(t *testing.T) {
	child := exec.Command("/bin/sleep", "30")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = child.Wait(); close(exited) }()
	defer func() {
		_ = child.Process.Kill()
		<-exited
	}()

	observer := LocalObserver()
	id, err := observer.Capture(child.Process.Pid)
	if err != nil || !id.Valid() || id.PID != child.Process.Pid {
		t.Fatalf("capture: %+v, %v", id, err)
	}
	if again, err := observer.Capture(id.PID); err != nil || again != id {
		t.Fatalf("unstable identity: first %+v then %+v (%v)", id, again, err)
	}
	if absent, err := observer.Absent(id); err != nil || absent {
		t.Fatalf("live group: absent=%t (%v)", absent, err)
	}
	stale := id
	stale.StartTicks++
	if absent, err := observer.Terminate(stale, 200*time.Millisecond); absent || !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("wrong start time: absent=%t (%v)", absent, err)
	}
	if absent, err := observer.Terminate(id, 300*time.Millisecond); err != nil || !absent {
		t.Fatalf("terminate: absent=%t (%v)", absent, err)
	}
	if _, err := observer.Capture(id.PID); err == nil {
		t.Fatal("exited process still has an identity")
	}
}
