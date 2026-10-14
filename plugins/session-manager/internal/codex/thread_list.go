package codex

import (
	"context"
	"encoding/json"
	"time"
)

// ThreadListPageSize is the page size requested from thread/list. Codex
// requires a limit; it is a page size, not a catalog bound.
const ThreadListPageSize = 50

// threadListSources are the root sources exact enroll accepts
// (validRootSource); thread/list is asked for exactly these.
var threadListSources = []string{"cli", "vscode", "exec", "appServer"}

// ThreadSummary is one thread/list row, read without resuming or loading the
// thread. Source stays raw: a non-root source may not be a string.
type ThreadSummary struct {
	ID             string
	SessionID      string
	Name           string
	Preview        string
	UpdatedAt      time.Time
	CWD            string
	ParentThreadID *string
	Source         json.RawMessage
}

// ThreadListPage is one native page. NextCursor is nil only when Codex
// reports no further page.
type ThreadListPage struct {
	Threads    []ThreadSummary
	NextCursor *string
}

// AdoptableRoot reports whether exact enroll would accept this row's identity
// in workspace: the folder matches exactly, and it is a root thread from a
// source enroll accepts (decodeThreadVersion's rules).
func (summary ThreadSummary) AdoptableRoot(workspace string) bool {
	var source string
	return summary.CWD == workspace && canonicalID.MatchString(summary.ID) && summary.SessionID == summary.ID &&
		summary.ParentThreadID == nil && json.Unmarshal(summary.Source, &source) == nil && validRootSource(source)
}

// ListThreads reads one thread/list page for cwd, newest update first. It
// starts, resumes and archives nothing.
func (c *Controller) ListThreads(ctx context.Context, cwd string, cursor *string) (ThreadListPage, error) {
	params := map[string]any{
		"archived":      false,
		"cwd":           cwd,
		"limit":         ThreadListPageSize,
		"sortKey":       "updated_at",
		"sortDirection": "desc",
		"sourceKinds":   append([]string(nil), threadListSources...),
	}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	var response struct {
		Data       []json.RawMessage `json:"data"`
		NextCursor *string           `json:"nextCursor"`
	}
	if err := c.call(ctx, "thread/list", params, &response, false); err != nil {
		return ThreadListPage{}, err
	}
	if response.Data == nil {
		return ThreadListPage{}, threadListProtocolError("the thread list page has no data")
	}
	page := ThreadListPage{Threads: make([]ThreadSummary, 0, len(response.Data)), NextCursor: response.NextCursor}
	for _, raw := range response.Data {
		summary, err := decodeThreadSummary(raw)
		if err != nil {
			return ThreadListPage{}, err
		}
		page.Threads = append(page.Threads, summary)
	}
	return page, nil
}

func decodeThreadSummary(raw json.RawMessage) (ThreadSummary, error) {
	var row struct {
		ID             *string         `json:"id"`
		SessionID      string          `json:"sessionId"`
		Name           *string         `json:"name"`
		Preview        string          `json:"preview"`
		UpdatedAt      *int64          `json:"updatedAt"`
		CWD            *string         `json:"cwd"`
		ParentThreadID *string         `json:"parentThreadId"`
		Source         json.RawMessage `json:"source"`
	}
	if json.Unmarshal(raw, &row) != nil || row.ID == nil || *row.ID == "" || row.UpdatedAt == nil || *row.UpdatedAt < 0 || row.CWD == nil {
		return ThreadSummary{}, threadListProtocolError("the thread list contains an invalid entry")
	}
	summary := ThreadSummary{
		ID: *row.ID, SessionID: row.SessionID, Preview: row.Preview, UpdatedAt: time.Unix(*row.UpdatedAt, 0).UTC(),
		CWD: *row.CWD, ParentThreadID: row.ParentThreadID, Source: row.Source,
	}
	if row.Name != nil {
		summary.Name = *row.Name
	}
	return summary, nil
}

func threadListProtocolError(message string) error {
	return &ControllerError{Kind: ErrorProtocol, Method: "thread/list", Message: message, DefiniteNoEffect: true}
}
