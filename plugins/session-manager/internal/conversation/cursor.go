package conversation

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"io"
	"strings"
)

const (
	scanGroupForward  = "ga"
	scanGroupBackward = "gb"
)

var ErrCursor = errors.New("cursor is invalid")

// Position is a byte boundary (JSONL) or a row seq (OpenCode). Index resumes
// within that record. Scan preserves a long-line boundary search across reads.
type position struct {
	Conversation string `json:"c"`
	Offset       int64  `json:"p"`
	Index        *int   `json:"i,omitempty"`
	Scan         string `json:"d,omitempty"`
	Origin       int64  `json:"s,omitempty"`
	GroupResults int    `json:"r,omitempty"`
}

func (p position) scanningGroup() bool {
	return p.Scan == scanGroupForward || p.Scan == scanGroupBackward
}

func encode(p position) string {
	raw, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func cursor(subject string, offset int64) string {
	return encode(position{Conversation: subject, Offset: offset})
}
func readPosition(subject string, q adapter.HistoryQuery, grouped bool) (p position, replaced bool, err error) {
	p.Conversation = subject
	if q.Before != "" && q.After != "" {
		return p, false, ErrCursor
	}
	value := q.Before
	if value == "" {
		value = q.After
	}
	if value == "" {
		return p, false, nil
	}
	if len(value) > 256 {
		return p, false, ErrCursor
	}
	raw, e := base64.RawURLEncoding.DecodeString(value)
	if e != nil {
		return p, false, ErrCursor
	}
	p = position{}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || p.Conversation == "" || p.Offset < 0 || p.Origin < 0 || p.GroupResults < 0 || (p.Index != nil && *p.Index < 0) {
		return p, false, ErrCursor
	}
	if d.Decode(new(any)) != io.EOF {
		return p, false, ErrCursor
	}
	if (p.Scan != "" && p.Scan != "b" && p.Scan != "a" && !(grouped && p.scanningGroup())) ||
		(p.GroupResults != 0 && !p.scanningGroup()) {
		return p, false, ErrCursor
	}
	if p.Conversation != subject {
		if q.After != "" {
			return position{Conversation: subject}, true, nil
		}
		return p, false, ErrCursor
	}
	if ((p.Scan == "a" || p.Scan == scanGroupForward) && (q.After == "" || p.Origin > p.Offset)) || ((p.Scan == "b" || p.Scan == scanGroupBackward) && (q.Before == "" || p.Origin < p.Offset)) || (p.Scan != "" && p.Index != nil) {
		return p, false, ErrCursor
	}
	if (p.Scan == scanGroupForward && p.Offset-p.Origin <= scanBudget) ||
		(p.Scan == scanGroupBackward && p.Origin-p.Offset <= scanBudget) {
		return p, false, ErrCursor
	}
	return p, false, nil
}
