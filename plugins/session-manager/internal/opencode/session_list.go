package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// SessionListPageSize is OpenCode's own default page size, sent explicitly
// so the page size stays the same whatever the server default becomes.
const SessionListPageSize = 50

// SessionSummary is one GET /api/session row, read without attaching to or
// loading the session.
type SessionSummary struct {
	ID        string
	ParentID  string
	Title     string
	Directory string
	UpdatedAt time.Time
}

// SessionListPage is one native page in provider order. NextCursor is nil
// only when OpenCode reports no further page.
type SessionListPage struct {
	Sessions   []SessionSummary
	NextCursor *string
}

// AdoptableRoot reports whether exact enroll would accept this row: a root
// session with an exact OpenCode ID whose folder is exactly workspace.
func (summary SessionSummary) AdoptableRoot(workspace string) bool {
	return sessionIDPattern.MatchString(summary.ID) && summary.ParentID == "" && summary.Directory == workspace
}

// ListSessions reads one session page for the controller's workspace in
// OpenCode's own order (order=desc; its sort key is undocumented). It
// creates and changes nothing.
func (controller *Controller) ListSessions(ctx context.Context, cursor *string) (SessionListPage, error) {
	query := make(url.Values)
	query.Set("directory", controller.workspace)
	query.Set("limit", strconv.Itoa(SessionListPageSize))
	query.Set("order", "desc")
	if cursor != nil {
		query.Set("cursor", *cursor)
	}
	var response struct {
		Data   []json.RawMessage `json:"data"`
		Cursor struct {
			Previous *string `json:"previous"`
			Next     *string `json:"next"`
		} `json:"cursor"`
	}
	if err := controller.requestBounded(ctx, http.MethodGet, "/api/session", query, nil, &response, maximumCatalog); err != nil {
		return SessionListPage{}, err
	}
	if response.Data == nil {
		return SessionListPage{}, errors.New("OpenCode returned a session page without data")
	}
	page := SessionListPage{Sessions: make([]SessionSummary, 0, len(response.Data))}
	if response.Cursor.Next != nil && *response.Cursor.Next != "" {
		next := *response.Cursor.Next
		page.NextCursor = &next
	}
	for _, raw := range response.Data {
		summary, err := decodeSessionSummary(raw)
		if err != nil {
			return SessionListPage{}, err
		}
		page.Sessions = append(page.Sessions, summary)
	}
	return page, nil
}

func decodeSessionSummary(raw json.RawMessage) (SessionSummary, error) {
	var row struct {
		ID       string `json:"id"`
		ParentID string `json:"parentID"`
		Title    string `json:"title"`
		Time     struct {
			Created *float64 `json:"created"`
			Updated *float64 `json:"updated"`
		} `json:"time"`
		Location struct {
			Directory *string `json:"directory"`
		} `json:"location"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID == "" || row.Location.Directory == nil {
		return SessionSummary{}, errors.New("OpenCode returned an invalid session list entry")
	}
	stamp := row.Time.Updated
	if stamp == nil {
		stamp = row.Time.Created
	}
	if stamp == nil || *stamp < 0 {
		return SessionSummary{}, errors.New("OpenCode returned a session list entry without a time")
	}
	return SessionSummary{
		ID: row.ID, ParentID: row.ParentID, Title: row.Title, Directory: *row.Location.Directory,
		UpdatedAt: time.UnixMilli(int64(*stamp)).UTC(),
	}, nil
}
