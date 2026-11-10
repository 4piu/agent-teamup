package codex

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

// readTransport answers every request with one canned result and keeps the
// last request it saw.
type readTransport struct {
	incoming chan []byte
	closed   chan struct{}
	once     sync.Once
	result   string
	mu       sync.Mutex
	method   string
	params   json.RawMessage
}

func (t *readTransport) ReadMessage() ([]byte, error) {
	select {
	case m := <-t.incoming:
		return m, nil
	case <-t.closed:
		return nil, io.EOF
	}
}
func (t *readTransport) WriteMessage(_ context.Context, message []byte) error {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(message, &request); err != nil {
		return err
	}
	t.mu.Lock()
	t.method, t.params = request.Method, request.Params
	t.mu.Unlock()
	t.incoming <- []byte(`{"id":` + string(request.ID) + `,"result":` + t.result + `}`)
	return nil
}
func (t *readTransport) Close() error { t.once.Do(func() { close(t.closed) }); return nil }

func readController(t *testing.T, result string) (*Controller, *readTransport) {
	t.Helper()
	transport := &readTransport{incoming: make(chan []byte, 4), closed: make(chan struct{}), result: result}
	controller := newController(transport, "", time.Second, true)
	go controller.readLoop()
	t.Cleanup(func() { controller.Close(context.Background()) })
	return controller, transport
}

// The answer is codex-cli 0.165.0's own account read (F-LIMIT2), redacted.
const accountRead = `{"ordinaryUsageAllowed":true,"rateLimits":{"limitId":"codex","limitName":null,"primary":{"usedPercent":76,"windowDurationMins":10080,"resetsAt":1794117663},"secondary":null,"credits":{"hasCredits":false,"unlimited":false,"balance":"0"},"planType":"prolite","rateLimitReachedType":null},"rateLimitsByLimitId":{"codex":{"limitId":"codex","limitName":null,"primary":{"usedPercent":76,"windowDurationMins":10080,"resetsAt":1794117663},"secondary":null,"planType":"prolite"},"codex_other":{"limitId":"codex_other","limitName":"Other","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1793940000},"secondary":null}},"rateLimitResetCredits":{"availableCount":1,"credits":null},"accountId":"x","rateLimitUpsell":null}`

func TestReadRateLimitsAsksTheModelFreeReadAndParsesEveryBucket(t *testing.T) {
	controller, transport := readController(t, accountRead)
	read, err := controller.ReadRateLimits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if transport.method != "account/rateLimits/read" || string(transport.params) != `{"excludeResetCreditDetails":true}` {
		t.Fatalf("%s %s", transport.method, transport.params)
	}
	if read.OrdinaryUsageAllowed == nil || !*read.OrdinaryUsageAllowed || len(read.Windows) != 2 {
		t.Fatalf("%+v", read)
	}
	codex, other := read.Windows[0], read.Windows[1]
	if codex.BucketID != "codex" || codex.Kind != "weekly" || codex.UsedPercent != 76 || codex.ResetsAt.Unix() != 1794117663 || codex.Source != "codex.app_server" {
		t.Fatalf("%+v", codex)
	}
	if other.BucketID != "codex_other" || *other.BucketLabel != "Other" || other.Kind != "five_hour" || other.UsedPercent != 100 {
		t.Fatalf("%+v", other)
	}
}

func TestReadRateLimitsFallsBackToTheSingleBucketAndKeepsAbsentFieldsNil(t *testing.T) {
	controller, _ := readController(t, `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1793940000}}}`)
	read, err := controller.ReadRateLimits(context.Background())
	if err != nil || read.OrdinaryUsageAllowed != nil || len(read.Windows) != 1 || read.Windows[0].UsedPercent != 100 {
		t.Fatalf("%+v %v", read, err)
	}
}

func TestParseRateLimitsPushSkipsNullWindows(t *testing.T) {
	at := time.Now().UTC()
	null := `{"rateLimits":{"limitId":"codex","limitName":null,"primary":null,"secondary":null,"rateLimitReachedType":null}}`
	if windows := ParseRateLimitsPush(json.RawMessage(null), at); len(windows) != 0 {
		t.Fatalf("%+v", windows)
	}
	if windows := ParseRateLimitsPush(json.RawMessage(`not json`), at); len(windows) != 0 {
		t.Fatalf("%+v", windows)
	}
	push := `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1793940000},"secondary":{"usedPercent":24,"windowDurationMins":10080,"resetsAt":1794500000}}}`
	windows := ParseRateLimitsPush(json.RawMessage(push), at)
	if len(windows) != 2 || windows[0].Slot != "primary" || windows[1].Kind != "weekly" || !windows[0].ObservedAt.Equal(at) {
		t.Fatalf("%+v", windows)
	}
}
