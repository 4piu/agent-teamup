package messagewire

import (
	"bytes"
	"encoding/json"
	"errors"
)

// ReplyFromIDs is an optional array. An explicit null is not an array; callers
// omit the field when admission should choose the reply owner.
type ReplyFromIDs []string

func (ids *ReplyFromIDs) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("reply_from_member_ids must be an array; omit it for the default")
	}
	var values []string
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	*ids = values
	return nil
}
