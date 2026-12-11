package webserver

import (
	"os"
	"testing"
	"time"
)

func TestConsumeStopKeepsRequestPublishedWhileReading(t *testing.T) {
	directory := t.TempDir()
	current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
	stale := Generation{PID: current.PID, StartedAt: current.StartedAt.Add(-time.Minute)}
	if err := RequestStop(directory, stale); err != nil {
		t.Fatal(err)
	}
	stop, err := consumeStop(directory, current, func(path string) (stopRequest, bool) {
		request, valid := readStopRequest(path)
		if !valid || !request.Equal(stale) {
			t.Fatal("did not read the stale request")
		}
		if err := RequestStop(directory, current); err != nil {
			t.Fatal(err)
		}
		return request, valid
	})
	if stop || err != nil {
		t.Fatalf("stale request stopped the server: %v, %v", stop, err)
	}
	if stop, err := ConsumeStop(directory, current); !stop || err != nil {
		t.Fatalf("current request did not survive: %v, %v", stop, err)
	}
	if stop, err := ConsumeStop(directory, current); stop || err != nil {
		t.Fatalf("current request was not consumed: %v, %v", stop, err)
	}
}
