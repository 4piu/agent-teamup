package acp

import (
	"encoding/json"
	"testing"
)

func TestContextuseLiveUpdateObserver(t *testing.T) {
	c := &Controller{}
	raw := json.RawMessage(`{"sessionId":"7e00b0bf-7e8b-4567-ac05-180c11e6a1d8","update":{"sessionUpdate":"usage_update","used":12318,"size":200000}}`)
	var got json.RawMessage
	c.update = func(value json.RawMessage) { got = value; _ = c.Updates() }
	c.recordUpdate(raw)
	if string(got) != string(raw) {
		t.Fatalf("update=%s", got)
	}
	raw[0] = ' '
	if got[0] != '{' {
		t.Fatal("observer retained caller memory")
	}
}
