package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// ValidateAutocompact checks the desired value against this adapter's latest
// range. SQL NULL represents the app's automatic limit.
func ValidateAutocompact(c adapter.Capabilities, app string, raw json.RawMessage) (*int64, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte(`"auto"`)) {
		return nil, nil
	}
	var count int64
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &count) != nil || count <= 0 {
		return nil, errors.New("autocompact must be auto or a positive integer")
	}
	if c.Autocompact == nil {
		return nil, fmt.Errorf("%s doesn't let Teamup set when it compacts.", app)
	}
	if count < c.Autocompact.Min || count > c.Autocompact.Max {
		return nil, fmt.Errorf("The auto-compact limit for %s must be between %d and %d tokens.", app, c.Autocompact.Min, c.Autocompact.Max)
	}
	return &count, nil
}
