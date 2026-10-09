package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// The intent header; these literals mirror internal/activity in the core.
const (
	intentHeader  = "Teamup-Intent"
	intentPassive = "passive"
)

const (
	workHoldPageLimit = 500
	maxWorkHoldPages  = 1000
)

// WorkHold is one ownership-episode hold. ReleasedAt is nil while open.
type WorkHold struct {
	ServiceID  string
	HoldID     string
	CreatedAt  time.Time
	ReleasedAt *time.Time
}

// ErrHoldReleased means the ID was released or tombstoned (HTTP 409
// hold_released). It is never launch authority.
var ErrHoldReleased = errors.New("work hold was released")

// ErrIncompleteHoldList means a listing did not provably reach its end.
var ErrIncompleteHoldList = errors.New("work-hold listing is incomplete")

// OpenWorkHold opens the hold for this client's service, or confirms the open
// one. created is true when this call opened it.
func (client *Client) OpenWorkHold(ctx context.Context, holdID string) (WorkHold, bool, error) {
	var raw json.RawMessage
	status, err := client.do(ctx, http.MethodPut, client.workHoldPath(holdID), nil, &raw)
	if err != nil {
		return WorkHold{}, false, workHoldError(err)
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return WorkHold{}, false, fmt.Errorf("open work hold returned HTTP %d", status)
	}
	hold, err := parseWorkHold(raw, client.document.ServiceID)
	if err != nil {
		return WorkHold{}, false, fmt.Errorf("open work hold: %w", err)
	}
	if hold.HoldID != holdID || hold.ReleasedAt != nil {
		return WorkHold{}, false, errors.New("open work hold: response does not describe the open requested hold")
	}
	return hold, status == http.StatusCreated, nil
}

// ReleaseWorkHold releases the hold idempotently. An absent ID comes back
// tombstoned, so a delayed open can never create it.
func (client *Client) ReleaseWorkHold(ctx context.Context, holdID string) (WorkHold, error) {
	var raw json.RawMessage
	status, err := client.do(ctx, http.MethodDelete, client.workHoldPath(holdID), nil, &raw)
	if err != nil {
		return WorkHold{}, workHoldError(err)
	}
	if status != http.StatusOK {
		return WorkHold{}, fmt.Errorf("release work hold returned HTTP %d", status)
	}
	hold, err := parseWorkHold(raw, client.document.ServiceID)
	if err != nil {
		return WorkHold{}, fmt.Errorf("release work hold: %w", err)
	}
	if hold.HoldID != holdID || hold.ReleasedAt == nil {
		return WorkHold{}, errors.New("release work hold: response does not describe the released requested hold")
	}
	return hold, nil
}

// ListOpenWorkHolds reads every page until next_cursor is null. It returns the
// complete list or an error wrapping ErrIncompleteHoldList, never a partial
// list. A complete traversal is not a transactional snapshot.
func (client *Client) ListOpenWorkHolds(ctx context.Context) ([]WorkHold, error) {
	holds := []WorkHold{}
	cursor := ""
	seenCursors := map[string]bool{}
	for page := 1; page <= maxWorkHoldPages; page++ {
		query := url.Values{"limit": {fmt.Sprint(workHoldPageLimit)}}
		if cursor != "" {
			query.Set("after", cursor)
		}
		var raw json.RawMessage
		status, err := client.do(ctx, http.MethodGet, "/v1/services/"+url.PathEscape(client.document.ServiceID)+"/work-holds?"+query.Encode(), nil, &raw)
		if err != nil {
			return nil, fmt.Errorf("%w: page %d: %w", ErrIncompleteHoldList, page, err)
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("%w: page %d returned HTTP %d", ErrIncompleteHoldList, page, status)
		}
		rows, next, last, err := parseWorkHoldPage(raw, client.document.ServiceID)
		if err != nil {
			return nil, fmt.Errorf("%w: page %d: %w", ErrIncompleteHoldList, page, err)
		}
		for _, hold := range rows {
			if len(holds) > 0 && hold.HoldID <= holds[len(holds)-1].HoldID {
				return nil, fmt.Errorf("%w: hold %q is out of order or repeated", ErrIncompleteHoldList, hold.HoldID)
			}
			holds = append(holds, hold)
		}
		if last {
			return holds, nil
		}
		if next == cursor || seenCursors[next] {
			return nil, fmt.Errorf("%w: cursor did not progress", ErrIncompleteHoldList)
		}
		seenCursors[next] = true
		cursor = next
	}
	return nil, fmt.Errorf("%w: more than %d pages", ErrIncompleteHoldList, maxWorkHoldPages)
}

func (client *Client) workHoldPath(holdID string) string {
	return "/v1/services/" + url.PathEscape(client.document.ServiceID) + "/work-holds/" + url.PathEscape(holdID)
}

// workHoldError maps exactly HTTP 409 hold_released to ErrHoldReleased and
// keeps the underlying *ResponseError reachable.
func workHoldError(err error) error {
	var response *ResponseError
	if errors.As(err, &response) && response.Status == http.StatusConflict && response.Code == "hold_released" {
		return fmt.Errorf("%w: %w", ErrHoldReleased, err)
	}
	return err
}

func requiredFields(raw json.RawMessage, names ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("response is not a JSON object")
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return nil, fmt.Errorf("response is missing %s", name)
		}
	}
	return fields, nil
}

func parseWorkHold(raw json.RawMessage, serviceID string) (WorkHold, error) {
	fields, err := requiredFields(raw, "service_id", "hold_id", "created_at", "released_at")
	if err != nil {
		return WorkHold{}, err
	}
	var hold WorkHold
	var created string
	if json.Unmarshal(fields["service_id"], &hold.ServiceID) != nil || json.Unmarshal(fields["hold_id"], &hold.HoldID) != nil ||
		json.Unmarshal(fields["created_at"], &created) != nil {
		return WorkHold{}, errors.New("work hold has invalid fields")
	}
	if hold.ServiceID != serviceID || hold.HoldID == "" {
		return WorkHold{}, errors.New("work hold belongs to another service or has no ID")
	}
	if hold.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return WorkHold{}, fmt.Errorf("work hold created_at: %w", err)
	}
	if !bytes.Equal(bytes.TrimSpace(fields["released_at"]), []byte("null")) {
		var released string
		if err := json.Unmarshal(fields["released_at"], &released); err != nil {
			return WorkHold{}, errors.New("work hold released_at is not a string or null")
		}
		at, err := time.Parse(time.RFC3339Nano, released)
		if err != nil || at.Before(hold.CreatedAt) {
			return WorkHold{}, errors.New("work hold released_at is invalid")
		}
		hold.ReleasedAt = &at
	}
	return hold, nil
}

// parseWorkHoldPage returns the page rows, the next cursor, and whether this
// is provably the last page (next_cursor present and null).
func parseWorkHoldPage(raw json.RawMessage, serviceID string) ([]WorkHold, string, bool, error) {
	fields, err := requiredFields(raw, "work_holds", "next_cursor")
	if err != nil {
		return nil, "", false, err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(fields["work_holds"], &items); err != nil || items == nil {
		return nil, "", false, errors.New("work_holds is not an array")
	}
	rows := make([]WorkHold, 0, len(items))
	for _, item := range items {
		hold, err := parseWorkHold(item, serviceID)
		if err != nil {
			return nil, "", false, err
		}
		if hold.ReleasedAt != nil {
			return nil, "", false, errors.New("listing returned a released hold")
		}
		rows = append(rows, hold)
	}
	if bytes.Equal(bytes.TrimSpace(fields["next_cursor"]), []byte("null")) {
		return rows, "", true, nil
	}
	var next string
	if err := json.Unmarshal(fields["next_cursor"], &next); err != nil || next == "" {
		return nil, "", false, errors.New("next_cursor is not a non-empty string or null")
	}
	return rows, next, false, nil
}
