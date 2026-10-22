package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
)

// AcknowledgmentIDs distinguishes an omitted send option from an explicit null.
// IDs and count are validated by the same core admission as acknowledge.
type AcknowledgmentIDs []string

func (ids *AcknowledgmentIDs) UnmarshalJSON(body []byte) error {
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return errors.New("acknowledge_ids must be an array; omit it for none")
	}
	var values []string
	if err := json.Unmarshal(body, &values); err != nil {
		return err
	}
	*ids = values
	return nil
}
