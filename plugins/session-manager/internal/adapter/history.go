package adapter

import (
	"encoding/json"
	"time"
)

// HistoryQuery asks for one page using cursors returned by the same adapter.
type HistoryQuery struct{ Before, After string }

// HistoryPage is oldest first, bounded by WORKERVIEW's scan and item budgets.
type HistoryPage struct {
	Conversation string        `json:"conversation"`
	Items        []HistoryItem `json:"items"`
	Older        string        `json:"-"`
	Newer        string        `json:"newer"`
	Replaced     bool          `json:"replaced"`
}

type HistoryItem struct {
	ID        string       `json:"id"`
	Kind      string       `json:"kind"`
	Text      string       `json:"text,omitempty"`
	TextBytes int          `json:"text_bytes,omitempty"`
	Tool      *HistoryTool `json:"tool,omitempty"`
	At        time.Time    `json:"-"`
}

type HistoryTool struct {
	Name        string `json:"name"`
	Summary     string `json:"summary"`
	Status      string `json:"status"`
	Input       string `json:"input"`
	Output      string `json:"output"`
	InputBytes  int    `json:"input_bytes"`
	OutputBytes int    `json:"output_bytes"`
}

// MarshalJSON makes the wire's required nullable fields explicit.
func (p HistoryPage) MarshalJSON() ([]byte, error) {
	type wire HistoryPage
	var older *string
	if p.Older != "" {
		older = &p.Older
	}
	return json.Marshal(struct {
		wire
		Older *string `json:"older"`
	}{wire(p), older})
}
func (i HistoryItem) MarshalJSON() ([]byte, error) {
	type wire HistoryItem
	var at *time.Time
	if !i.At.IsZero() {
		v := i.At.UTC()
		at = &v
	}
	return json.Marshal(struct {
		wire
		At *time.Time `json:"at"`
	}{wire(i), at})
}
