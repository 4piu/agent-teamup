package localroom

import (
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type slowReader struct {
	reader io.Reader
	delay  time.Duration
}

func (slow slowReader) Read(buffer []byte) (int, error) {
	time.Sleep(slow.delay)
	return slow.reader.Read(buffer[:min(len(buffer), 1)])
}

// The response timer starts only once the body has been read: a body that
// takes longer than the timer to upload still completes, and the timer then
// bounds the wait for the answer.
func TestUploadTimerStartsAtBodyEnd(t *testing.T) {
	var expired atomic.Bool
	body := &endTimer{reader: slowReader{strings.NewReader("abcdef"), 20 * time.Millisecond},
		after: 50 * time.Millisecond, expire: func() { expired.Store(true) }}
	defer body.stop()
	data, err := io.ReadAll(body) // about 140 ms, well past the 50 ms timer
	if err != nil || string(data) != "abcdef" {
		t.Fatalf("read %q: %v", data, err)
	}
	if expired.Load() {
		t.Fatal("timer fired while the body was still uploading")
	}
	time.Sleep(120 * time.Millisecond)
	if !expired.Load() {
		t.Fatal("timer did not bound the wait after the body ended")
	}
}
