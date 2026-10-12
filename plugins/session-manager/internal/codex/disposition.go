package codex

import (
	"context"
	"encoding/json"
	"errors"
)

// P3b B4 conversation disposition. These calls and classifiers are
// CANDIDATES: the session manager registers them as verified only after an
// owner-approved disposable probe on the pinned version (B4 note §6). Until
// then no production removal sends them.

// ArchiveThread asks the app-server to archive one exact thread. A lost
// reply is an unknown outcome, observed afterwards, never resent.
func (c *Controller) ArchiveThread(ctx context.Context, threadID string) error {
	if !canonicalID.MatchString(threadID) {
		return errors.New("invalid exact thread ID")
	}
	var response json.RawMessage
	return c.call(ctx, "thread/archive", map[string]any{"threadId": threadID}, &response, true)
}

// DeleteThread asks the app-server to delete one exact thread.
func (c *Controller) DeleteThread(ctx context.Context, threadID string) error {
	if !canonicalID.MatchString(threadID) {
		return errors.New("invalid exact thread ID")
	}
	var response json.RawMessage
	return c.call(ctx, "thread/delete", map[string]any{"threadId": threadID}, &response, true)
}

// ArchivedThreadListed reports whether an exact thread ID appears, as a
// positive match, in the store's archived thread listing (candidate archive
// proof). Absence from the listing proves nothing.
func (c *Controller) ArchivedThreadListed(ctx context.Context, threadID string) (bool, error) {
	if !canonicalID.MatchString(threadID) {
		return false, errors.New("invalid exact thread ID")
	}
	cursor := ""
	for page := 0; page < 1000; page++ {
		params := map[string]any{"archived": true}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var response struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := c.call(ctx, "thread/list", params, &response, false); err != nil {
			return false, err
		}
		for _, thread := range response.Data {
			if thread.ID == threadID {
				return true, nil
			}
		}
		if response.NextCursor == nil || *response.NextCursor == "" {
			return false, nil
		}
		cursor = *response.NextCursor
	}
	return false, errors.New("archived thread listing did not finish")
}

// ThreadAbsent classifies a thread/read answer as the candidate not-found
// of one exact thread in the store the controller runs on. The disposable
// probe on codex-cli 0.162.1 (2026-10-12) observed `-32600 "thread not
// loaded: <id>"` after thread/delete, after a restart, and from another
// store. It also observed the same answer for a turnless thread that was
// never persisted, so absence of a never-persisted thread and deletion
// look alike; it stays a candidate until a probe with a turn-bearing
// (persisted) thread confirms that an existing rollout reads normally. Any
// other error, including transport, timeout or authentication, is not
// absence.
func ThreadAbsent(err error, threadID string) bool {
	var native *ControllerError
	return errors.As(err, &native) && native.Kind == ErrorRPC && native.Method == "thread/read" &&
		native.Code == -32600 && native.Message == "thread not loaded: "+threadID
}
