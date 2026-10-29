package connectorchat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func deliveryTestID(prefix string, n int) string { return fmt.Sprintf("%s_%025d0", prefix, n) }

func checkDeliverySchema(t *testing.T, body []byte) {
	t.Helper()
	schemaBody, err := os.ReadFile("testdata/delivery_record.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaJSON, value any
	if err = json.Unmarshal(schemaBody, &schemaJSON); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err = c.AddResource("urn:teamup:delivery-record", schemaJSON); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("urn:teamup:delivery-record")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Validate(value); err != nil {
		t.Fatal(err)
	}
}

// R-43: measure the shipping encoder, including its HTML escaping, rather
// than an independent test serialization of a similar record.
func TestDeliveryRecordMaxSettingsCompactJSONIsBounded(t *testing.T) {
	r := EmptyDeliveryRecord()
	r.DeliveredThrough = maxDeliveryInteger - 200
	r.InstructionsThrough = maxDeliveryInteger
	r.SeenDropped = maxDeliveryInteger
	r.Batch = &LandingBatch{ID: deliveryTestID("bat", 1), Attempt: maxDeliveryInteger,
		Through: maxDeliveryInteger, InstructionsThrough: maxDeliveryInteger,
		MessageBytes: 262144, BatchBytes: 262144, K: maxDeliveryInteger, V: maxDeliveryInteger}
	for i := 0; i < 100; i++ {
		r.SeenPending = append(r.SeenPending, deliveryTestID("msg", i))
		r.ReadAhead = append(r.ReadAhead, ReadAheadItem{ID: deliveryTestID("msg", i), Sequence: maxDeliveryInteger - int64(i), Urgent: false})
		r.Batch.Shown = append(r.Batch.Shown, ShownMessage{ID: deliveryTestID("msg", i), Cut: false})
		r.Batch.Instructions = append(r.Batch.Instructions, LandingInstruction{Source: "channel", ChannelID: deliveryTestID("chn", i), Revision: maxDeliveryInteger})
	}
	for _, collapsed := range []bool{false, true} {
		if collapsed {
			r.Batch.Instructions = nil
			r.Batch.InstructionCount = maxDeliveryInteger
		}
		body, err := EncodeDeliveryRecord(r)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) > 32768 {
			t.Fatalf("shipping record: %d bytes", len(body))
		}
		checkDeliverySchema(t, body)
		got, err := DecodeDeliveryRecord(body)
		if err != nil {
			t.Fatal(err)
		}
		roundtrip, err := EncodeDeliveryRecord(got)
		if err != nil || !bytes.Equal(body, roundtrip) {
			t.Fatalf("unstable encoding: %v", err)
		}
	}
}

func TestDeliveryRecordRejectsUnsupportedOrIncompleteState(t *testing.T) {
	body, err := EncodeDeliveryRecord(EmptyDeliveryRecord())
	if err != nil {
		t.Fatal(err)
	}
	checkDeliverySchema(t, body)
	for _, bad := range [][]byte{
		[]byte(`{}`), []byte(`null`), []byte(`{"delivered_through":0}`),
		bytes.Replace(body, []byte(`"seen_pending":[]`), []byte(`"seen_pending":null`), 1),
		append(append([]byte{}, body...), []byte(` {}`)...),
		bytes.Replace(body, []byte(`"batch":null`), []byte(`"batch":null,"extra":true`), 1),
	} {
		if _, err := DecodeDeliveryRecord(bad); err == nil {
			t.Fatalf("accepted unsupported state %s", bad)
		}
	}
}

func TestDeliveryRecordRejectsExplicitEmptyOptionalRebuildFields(t *testing.T) {
	r := EmptyDeliveryRecord()
	r.Batch = &LandingBatch{ID: deliveryTestID("bat", 1), Attempt: 1, Through: 1, Shown: []ShownMessage{}, MessageBytes: 512, BatchBytes: 8192}
	body, err := EncodeDeliveryRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"ins":[]`, `"ic":0`, `"ins":[{"src":"room","id":"","rev":1}]`} {
		malformed := bytes.Replace(body, []byte(`"shown":[]`), []byte(`"shown":[],`+field), 1)
		if _, err := DecodeDeliveryRecord(malformed); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
}
