package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestUsageWarnPercentClampedAndBadResetStillReports(t *testing.T) {
	ws := ParseRateLimitsPush(json.RawMessage(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":120,"windowDurationMins":300,"resetsAt":"unknown"},"secondary":{"usedPercent":-5,"windowDurationMins":10080,"resetsAt":1794117663}}}`), time.Now().UTC())
	if len(ws) != 2 || ws[0].UsedPercent != 100 || ws[0].ResetsAt != nil || ws[1].UsedPercent != 0 || ws[1].ResetsAt.Location() != time.UTC {
		t.Fatalf("%+v", ws)
	}
}

type usageTransport struct {
	incoming chan []byte
	sent     chan map[string]json.RawMessage
	closed   chan struct{}
	once     sync.Once
}

func (p *usageTransport) ReadMessage() ([]byte, error) {
	select {
	case b := <-p.incoming:
		return b, nil
	case <-p.closed:
		return nil, io.EOF
	}
}
func (p *usageTransport) WriteMessage(ctx context.Context, b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	select {
	case p.sent <- m:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closed:
		return io.EOF
	}
}
func (p *usageTransport) Close() error { p.once.Do(func() { close(p.closed) }); return nil }
func (p *usageTransport) next(t *testing.T, method string) json.RawMessage {
	t.Helper()
	select {
	case m := <-p.sent:
		var got string
		_ = json.Unmarshal(m["method"], &got)
		if got != method {
			t.Fatalf("method %s, want %s", got, method)
		}
		return m["id"]
	case <-time.After(time.Second):
		t.Fatal("no request: " + method)
		return nil
	}
}
func (p *usageTransport) answer(id json.RawMessage, result string) {
	p.incoming <- []byte(`{"id":` + string(id) + `,"result":` + result + `}`)
}
func usageInitializeResult() string {
	home, _ := json.Marshal(filepath.Join(filepath.VolumeName(os.TempDir())+string(filepath.Separator), "fake-codex-home"))
	return `{"userAgent":"codex/0.165.0","platformOs":"` + hostPlatformOS() + `","codexHome":` + string(home) + `}`
}

func usageController(t *testing.T) (*Controller, *usageTransport, <-chan []RuntimeLimitWindow) {
	p := &usageTransport{incoming: make(chan []byte, 16), sent: make(chan map[string]json.RawMessage, 16), closed: make(chan struct{})}
	c := newController(p, "", time.Second, true)
	readings := make(chan []RuntimeLimitWindow, 16)
	c.usage = func(ws []RuntimeLimitWindow) { readings <- ws }
	go c.readLoop()
	t.Cleanup(func() {
		c.Close(context.Background())
		if c.usagePoll != nil {
			c.usagePoll.Wait()
		}
	})
	initialized := make(chan error, 1)
	go func() { initialized <- c.initialize(context.Background()) }()
	id := p.next(t, "initialize")
	p.answer(id, usageInitializeResult())
	p.next(t, "initialized")
	if err := <-initialized; err != nil {
		t.Fatal(err)
	}
	return c, p, readings
}

func TestUsageWarnCodexInitializedTurnAndIdleReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, p, readings := usageController(t)
		answer := func() {
			id := p.next(t, "account/rateLimits/read")
			p.answer(id, accountRead)
			ws := <-readings
			if len(ws) != 2 || ws[0].Source != "codex.app_server" || !ws[0].ObservedAt.Equal(time.Now().UTC()) {
				t.Fatal(ws)
			}
		}
		answer()
		cursor := c.NotificationCursor()
		// Pushes and turn completion are still observable independently of the read.
		p.incoming <- []byte(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","primary":{"usedPercent":42,"windowDurationMins":300}}}}`)
		p.incoming <- []byte(`{"method":"turn/completed","params":{"threadId":"test","turn":{"id":"turn","status":"completed"}}}`)
		answer()
		e, err := c.WaitNotificationAfter(context.Background(), cursor)
		if err != nil || e.Method != "account/rateLimits/updated" || e.ObservedAt.IsZero() {
			t.Fatal(e, err)
		}
		time.Sleep(5 * time.Minute)
		answer()
		select {
		case m := <-p.sent:
			t.Fatal("unexpected request", m)
		default:
		}
	})
}

func TestUsageWarnCodexFailureAndTimeoutRetryWithoutEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, p, readings := usageController(t)
		var logs bytes.Buffer
		old := log.Writer()
		log.SetOutput(&logs)
		defer log.SetOutput(old)
		id := p.next(t, "account/rateLimits/read")
		p.incoming <- []byte(`{"id":` + string(id) + `,"error":{"code":-32000,"message":"offline"}}`)
		synctest.Wait()
		time.Sleep(5 * time.Minute)
		id = p.next(t, "account/rateLimits/read")
		time.Sleep(10 * time.Second)
		synctest.Wait()
		p.answer(id, accountRead) // valid late response changes nothing
		synctest.Wait()
		select {
		case <-readings:
			t.Fatal("read error published")
		default:
		}
		if c.NotificationCursor() != 0 {
			t.Fatal("usage emitted lifecycle notification")
		}
		time.Sleep(4*time.Minute + 50*time.Second)
		id = p.next(t, "account/rateLimits/read")
		p.answer(id, accountRead)
		<-readings
		synctest.Wait()
		if strings.Count(logs.String(), "Codex usage read failed") != 1 {
			t.Fatal(logs.String())
		}
	})
}
