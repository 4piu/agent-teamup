package main

import (
	"encoding/json"
	"testing"
)

func TestCurrentTextAttachReceipt(t *testing.T) {
	const subject = "123e4567-e89b-12d3-a456-426614174000"
	body := `{"attached":true,"native_subject":"` + subject + `","room_instructions":{"text":"whole policy"}}`
	receipt := func(text string, extra map[string]any) []byte {
		m := map[string]any{"content": []map[string]string{{"type": "text", "text": text}}}
		for k, v := range extra {
			m[k] = v
		}
		data, _ := json.Marshal(m)
		return data
	}
	for _, prefix := range []string{"", oversizedAttachPrefix} {
		if err := validateAttachReceipt(receipt(prefix+body, nil), subject); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string][]byte{
		"old structured":  []byte(`{"structuredContent":` + body + `}`),
		"duplicate":       receipt(body, map[string]any{"structuredContent": map[string]any{"attached": true}}),
		"error":           receipt(body, map[string]any{"isError": true}),
		"wrong thread":    receipt(`{"attached":true,"native_subject":"other"}`, nil),
		"not attached":    receipt(`{"attached":false,"native_subject":"`+subject+`"}`, nil),
		"wrong marker":    receipt("[oversized result: abbreviated]\n"+body, nil),
		"repeated marker": receipt(oversizedAttachPrefix+oversizedAttachPrefix+body, nil),
		"extra JSON":      receipt(body+`{}`, nil),
		"nontext":         []byte(`{"content":[{"type":"image","text":` + string(mustJSON(body)) + `}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			if validateAttachReceipt(data, subject) == nil {
				t.Fatal("invalid attach accepted")
			}
		})
	}
}
func mustJSON(v any) []byte { data, _ := json.Marshal(v); return data }
