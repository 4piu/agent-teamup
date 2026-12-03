package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/identity"
)

const maxDeliveryInteger int64 = 1<<53 - 1
const MaxDeliveryRecordBytes = 32768
const MaxPendingSeen = 100

// DeliveryRecord is connector-owned metadata stored opaquely by the room.
// Message bodies, the stream cursor and a delivery queue never belong here.
type DeliveryRecord struct {
	DeliveredThrough    int64                `json:"delivered_through"`
	InstructionsThrough int64                `json:"instructions_through"`
	Batch               *LandingBatch        `json:"batch"`
	SeenPending         []string             `json:"seen_pending"`
	ReadAhead           []ReadAheadItem      `json:"read_ahead"`
	SeenDropped         int64                `json:"sd,omitempty"`
	LimitHold           *DeliveryLimitHold   `json:"limit_hold"`
	LimitSubject        string               `json:"limit_subject,omitempty"`
	LimitObservedAt     *time.Time           `json:"limit_observed_at,omitempty"`
	LimitAccepted       []AcceptedLimitBatch `json:"limit_accepted,omitempty"`
	LimitReplay         []string             `json:"limit_replay,omitempty"`
	LimitPartialReads   []ReadAheadItem      `json:"limit_partial_reads,omitempty"`
	LimitTryNow         bool                 `json:"limit_try_now,omitempty"`
}

// AcceptedLimitBatch keeps only the metadata needed after native admission.
type AcceptedLimitBatch struct {
	ID       string   `json:"id"`
	Through  int64    `json:"through"`
	Shown    []string `json:"shown"`
	NativeID string   `json:"native_id,omitempty"`
}

func (b *AcceptedLimitBatch) UnmarshalJSON(body []byte) error {
	type plain AcceptedLimitBatch
	return recordObject(body, (*plain)(b), []string{"id", "through", "shown"}, "")
}

type DeliveryLimitHold struct {
	Since    time.Time     `json:"since"`
	ResetsAt *time.Time    `json:"resets_at"`
	RetryAt  time.Time     `json:"retry_at"`
	Source   string        `json:"source"`
	Refused  *LandingBatch `json:"refused"`
}

func (h *DeliveryLimitHold) Status() *connectorprotocol.LimitHold {
	if h == nil {
		return nil
	}
	return (&connectorprotocol.LimitHold{Since: h.Since, ResetsAt: h.ResetsAt, RetryAt: h.RetryAt}).Clone()
}

func (h *DeliveryLimitHold) UnmarshalJSON(body []byte) error {
	type plain DeliveryLimitHold
	return recordObject(body, (*plain)(h), []string{"since", "resets_at", "retry_at", "source", "refused"}, "resets_at", "refused")
}

type ReadAheadItem struct {
	ID       string `json:"id"`
	Sequence int64  `json:"sequence"`
	Urgent   bool   `json:"urgent"`
}
type LandingInstruction struct {
	Source    string `json:"src"`
	ChannelID string `json:"id,omitempty"`
	Revision  int64  `json:"rev"`
}
type LandingBatch struct {
	ID                  string               `json:"id"`
	Attempt             int64                `json:"attempt"`
	Through             int64                `json:"through"`
	InstructionsThrough int64                `json:"instructions_through"`
	Shown               []string             `json:"shown"`
	K                   int64                `json:"k"`
	V                   int64                `json:"v"`
	Instructions        []LandingInstruction `json:"ins,omitempty"`
	InstructionCount    int64                `json:"ic,omitempty"`
	// Usage holds the landing's usage lines as the plan wrote them, so a
	// rebuilt prompt carries the same text.
	Usage  []string `json:"usage,omitempty"`
	Resume bool     `json:"resume,omitempty"`
}

func EmptyDeliveryRecord() DeliveryRecord {
	return DeliveryRecord{SeenPending: []string{}, ReadAhead: []ReadAheadItem{}}
}

func (r DeliveryRecord) Clone() DeliveryRecord {
	r.SeenPending = append([]string{}, r.SeenPending...)
	r.ReadAhead = append([]ReadAheadItem{}, r.ReadAhead...)
	r.Batch = r.Batch.clone()
	r.LimitAccepted = slices.Clone(r.LimitAccepted)
	for i := range r.LimitAccepted {
		r.LimitAccepted[i].Shown = slices.Clone(r.LimitAccepted[i].Shown)
	}
	r.LimitReplay = slices.Clone(r.LimitReplay)
	r.LimitPartialReads = slices.Clone(r.LimitPartialReads)
	if r.LimitObservedAt != nil {
		at := *r.LimitObservedAt
		r.LimitObservedAt = &at
	}
	if r.LimitHold != nil {
		h := *r.LimitHold
		h.ResetsAt = h.Status().ResetsAt
		h.Refused = h.Refused.clone()
		r.LimitHold = &h
	}
	return r
}

func (b *LandingBatch) clone() *LandingBatch {
	if b == nil {
		return nil
	}
	copy := *b
	copy.Shown = append([]string{}, b.Shown...)
	copy.Instructions = slices.Clone(b.Instructions)
	copy.Usage = slices.Clone(b.Usage)
	return &copy
}

func EncodeDeliveryRecord(r DeliveryRecord) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(r)
	if err == nil && len(body) > MaxDeliveryRecordBytes {
		return nil, fmt.Errorf("delivery record exceeds %d bytes", MaxDeliveryRecordBytes)
	}
	return body, err
}

func DecodeDeliveryRecord(body []byte) (DeliveryRecord, error) {
	var r DeliveryRecord
	if len(body) > MaxDeliveryRecordBytes {
		return r, errors.New("delivery record exceeds its schema bound")
	}
	if err := recordObject(body, &r, []string{"delivered_through", "instructions_through", "batch", "seen_pending", "read_ahead"}, "batch", "limit_hold"); err != nil {
		return r, err
	}
	return r, r.Validate()
}

func (b *LandingBatch) UnmarshalJSON(body []byte) error {
	type plain LandingBatch
	if err := recordObject(body, (*plain)(b), []string{"id", "attempt", "through", "instructions_through", "shown", "k", "v"}, ""); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	if _, ok := fields["ins"]; ok && len(b.Instructions) == 0 {
		return errors.New("empty delivery instruction list")
	}
	if _, ok := fields["ic"]; ok && b.InstructionCount < 1 {
		return errors.New("invalid delivery instruction count")
	}
	return nil
}
func (v *ReadAheadItem) UnmarshalJSON(body []byte) error {
	type plain ReadAheadItem
	return recordObject(body, (*plain)(v), []string{"id", "sequence", "urgent"}, "")
}
func (v *LandingInstruction) UnmarshalJSON(body []byte) error {
	type plain LandingInstruction
	if err := recordObject(body, (*plain)(v), []string{"src", "rev"}, ""); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(body, &fields)
	if _, ok := fields["id"]; ok && v.Source == "room" {
		return errors.New("room instruction has a channel id")
	}
	return nil
}

func recordObject(body []byte, target any, required []string, nullable ...string) error {
	d := json.NewDecoder(bytes.NewReader(body))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("delivery record value must be an object")
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] != nil {
			return errors.New("duplicate or invalid delivery record field")
		}
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return err
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) && !slices.Contains(nullable, name) {
			return fmt.Errorf("delivery record field %s is null", name)
		}
		fields[name] = raw
	}
	if _, err = d.Token(); err != nil {
		return err
	}
	var trailing any
	if d.Decode(&trailing) != io.EOF {
		return errors.New("trailing delivery record data")
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("delivery record omitted %s", name)
		}
	}
	d = json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	return d.Decode(target)
}

func deliveryInteger(n int64) bool { return n >= 0 && n <= maxDeliveryInteger }
func (r DeliveryRecord) Validate() error {
	bad := func() error { return errors.New("invalid delivery record state") }
	if !deliveryInteger(r.DeliveredThrough) || !deliveryInteger(r.InstructionsThrough) || !deliveryInteger(r.SeenDropped) || r.SeenPending == nil || r.ReadAhead == nil || len(r.SeenPending) > 100 || len(r.ReadAhead) > 100 {
		return bad()
	}
	ids := map[string]bool{}
	for _, id := range r.SeenPending {
		if identity.Validate(id, "msg") != nil || ids[id] {
			return bad()
		}
		ids[id] = true
	}
	ids = map[string]bool{}
	for _, v := range r.ReadAhead {
		if identity.Validate(v.ID, "msg") != nil || ids[v.ID] || !deliveryInteger(v.Sequence) || v.Sequence <= r.DeliveredThrough {
			return bad()
		}
		ids[v.ID] = true
	}
	h := r.LimitHold
	if h == nil && r.LimitTryNow || (h != nil || len(r.LimitAccepted) > 0 || r.LimitObservedAt != nil) && r.LimitSubject == "" {
		return bad()
	}
	if h != nil {
		switch h.Source {
		case "claude", "codex", "opencode", "copilot":
		default:
			return bad()
		}
		if h.Since.IsZero() || h.RetryAt.Before(h.Since) {
			return bad()
		}
	}
	ids = map[string]bool{}
	for _, id := range r.LimitReplay {
		if identity.Validate(id, "msg") != nil || ids[id] {
			return bad()
		}
		ids[id] = true
	}
	if r.Batch != nil && (r.Batch.Through < r.DeliveredThrough || r.Batch.Through == r.DeliveredThrough && !r.Batch.Resume && len(r.LimitReplay) == 0) {
		return bad()
	}
	ids = map[string]bool{}
	for _, item := range r.LimitPartialReads {
		if r.Batch == nil || !slices.Contains(r.Batch.Shown, item.ID) || !deliveryInteger(item.Sequence) ||
			item.Sequence <= r.Batch.Through || ids[item.ID] {
			return bad()
		}
		ids[item.ID] = true
	}
	acceptedIDs := map[string]bool{}
	for _, batch := range r.LimitAccepted {
		if identity.Validate(batch.ID, "bat") != nil || acceptedIDs[batch.ID] || !deliveryInteger(batch.Through) ||
			batch.Shown == nil || len(batch.Shown) > 100 || len(batch.NativeID) > 128 {
			return bad()
		}
		acceptedIDs[batch.ID] = true
		ids = map[string]bool{}
		for _, id := range batch.Shown {
			if identity.Validate(id, "msg") != nil || ids[id] {
				return bad()
			}
			ids[id] = true
		}
	}
	batches := []*LandingBatch{r.Batch}
	if h != nil {
		batches = append(batches, h.Refused)
	}
	for _, b := range batches {
		if b == nil {
			continue
		}
		if identity.Validate(b.ID, "bat") != nil || !deliveryInteger(b.Attempt) || b.Attempt < 1 || !deliveryInteger(b.Through) || !deliveryInteger(b.InstructionsThrough) || b.Shown == nil || len(b.Shown) > 100 || !deliveryInteger(b.K) || !deliveryInteger(b.V) || b.V > b.K || !deliveryInteger(b.InstructionCount) || len(b.Instructions) > 100 || (len(b.Instructions) > 0 && b.InstructionCount > 0) {
			return bad()
		}
		ids = map[string]bool{}
		for _, id := range b.Shown {
			if identity.Validate(id, "msg") != nil || ids[id] {
				return bad()
			}
			ids[id] = true
		}
		if len(b.Usage) > maxUsageLines {
			return bad()
		}
		for _, line := range b.Usage {
			if !strings.HasPrefix(line, "Usage: ") || utf8.RuneCountInString(line) > maxUsageLineRunes || strings.ContainsAny(line, "\r\n") {
				return bad()
			}
		}
		ids = map[string]bool{}
		for _, v := range b.Instructions {
			if v.Source != "room" && v.Source != "channel" || !deliveryInteger(v.Revision) || v.Revision < 1 || v.Source == "room" && v.ChannelID != "" || v.Source == "channel" && identity.Validate(v.ChannelID, "chn") != nil {
				return bad()
			}
			key := v.Source + v.ChannelID
			if ids[key] {
				return bad()
			}
			ids[key] = true
		}
	}
	return nil
}
