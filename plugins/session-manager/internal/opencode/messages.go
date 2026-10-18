package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

const (
	// maximumMessageLimit is the most records the server returns in one page;
	// it rejects a larger limit.
	maximumMessageLimit = 200
	// maximumMessagePage bounds one page of message records. A record carries
	// whole tool output, so the page is far larger than an ordinary reply; the
	// bound is a safety stop against a runaway response, not a size users meet.
	maximumMessagePage = 64 << 20
)

// MessagePage is one page of a session's message records, newest first.
// Records are the server's JSON, undecoded: the record types are many and
// grow between versions, so each reader decodes only what it uses.
type MessagePage struct {
	Records []json.RawMessage
	// Next is the opaque cursor of the following (older) page; empty when this
	// page reaches the oldest record.
	Next string
}

// Messages reads one page of the session's message records, newest first,
// continuing from cursor (empty starts at the newest). A limit of zero takes
// the server's default page size. An unknown session is ErrSessionNotFound.
func (controller *Controller) Messages(ctx context.Context, sessionID, cursor string, limit int) (MessagePage, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return MessagePage{}, errors.New("exact OpenCode session ID is required")
	}
	if limit < 0 || limit > maximumMessageLimit {
		return MessagePage{}, errors.New("OpenCode message page limit is out of range")
	}
	query := make(url.Values)
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	// The server does not accept an order together with a cursor: the cursor
	// carries the direction of the walk that issued it.
	if cursor == "" {
		query.Set("order", "desc")
	} else {
		query.Set("cursor", cursor)
	}
	var body json.RawMessage
	path := "/api/session/" + url.PathEscape(sessionID) + "/message"
	if err := controller.requestBounded(ctx, http.MethodGet, path, query, nil, &body, maximumMessagePage); err != nil {
		var status *httpStatusError
		if errors.As(err, &status) && status.status == http.StatusNotFound {
			return MessagePage{}, ErrSessionNotFound
		}
		return MessagePage{}, err
	}
	var response struct {
		Data   []json.RawMessage `json:"data"`
		Cursor struct {
			Next *string `json:"next"`
		} `json:"cursor"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return MessagePage{}, errors.New("OpenCode API returned an invalid response")
	}
	page := MessagePage{Records: response.Data}
	if response.Cursor.Next != nil && len(response.Data) > 0 {
		page.Next = *response.Cursor.Next
	}
	return page, nil
}
