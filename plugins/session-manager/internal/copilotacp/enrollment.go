package copilotacp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"regexp"
)

const (
	maximumSessionListPages  = 100
	maximumSessionsPerPage   = 1000
	maximumListedSessions    = 10000
	maximumSessionListCursor = 2048
)

var nativeConversationReferencePattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type SessionInfo struct {
	ID  string `json:"sessionId"`
	CWD string `json:"cwd"`
}

type sessionListPage struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor *string       `json:"nextCursor"`
}

type sessionPageFetcher func(context.Context, string, *string) (sessionListPage, error)

type SessionResolutionError struct{ Code string }

func (failure *SessionResolutionError) Error() string {
	switch failure.Code {
	case "not_found":
		return "native conversation reference was not found"
	case "ambiguous":
		return "native conversation reference was not unique"
	default:
		return "native conversation reference could not be resolved"
	}
}

func AsSessionResolutionError(err error) (*SessionResolutionError, bool) {
	var target *SessionResolutionError
	return target, errors.As(err, &target)
}

// NativeConversationReference derives the public projection reference without
// exposing the exact Copilot session UUID in service-command history.
func NativeConversationReference(sessionID string) (string, error) {
	if !canonicalSessionID.MatchString(sessionID) {
		return "", errors.New("invalid exact native conversation identity")
	}
	sum := sha256.Sum256([]byte(AdapterID + "\x00" + SubjectNamespace + "\x00" + sessionID))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// ResolveSessionReference exhausts the ACP session catalog for one workspace
// and requires exactly one valid matching session. It performs no native
// lifecycle or prompt effect.
func (controller *Controller) ResolveSessionReference(ctx context.Context, cwd, reference string) (SessionInfo, error) {
	return resolveSessionReference(ctx, cwd, reference, func(ctx context.Context, cwd string, cursor *string) (sessionListPage, error) {
		params := map[string]any{"cwd": cwd}
		if cursor != nil {
			params["cursor"] = *cursor
		}
		var page sessionListPage
		if err := controller.call(ctx, "session/list", params, &page, false); err != nil {
			return sessionListPage{}, err
		}
		return page, nil
	})
}

func resolveSessionReference(ctx context.Context, cwd, reference string, fetch sessionPageFetcher) (SessionInfo, error) {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd || !nativeConversationReferencePattern.MatchString(reference) || fetch == nil {
		return SessionInfo{}, errors.New("invalid session reference query")
	}
	seenSessions := make(map[string]bool)
	seenCursors := make(map[string]bool)
	var cursor *string
	var match SessionInfo
	matches, total := 0, 0
	for pageNumber := 0; pageNumber < maximumSessionListPages; pageNumber++ {
		page, err := fetch(ctx, cwd, cursor)
		if err != nil {
			return SessionInfo{}, err
		}
		if len(page.Sessions) > maximumSessionsPerPage || total+len(page.Sessions) > maximumListedSessions {
			return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
		}
		total += len(page.Sessions)
		for _, candidate := range page.Sessions {
			if !canonicalSessionID.MatchString(candidate.ID) || !filepath.IsAbs(candidate.CWD) || filepath.Clean(candidate.CWD) != candidate.CWD || candidate.CWD != cwd || seenSessions[candidate.ID] {
				return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
			}
			seenSessions[candidate.ID] = true
			candidateReference, referenceErr := NativeConversationReference(candidate.ID)
			if referenceErr != nil {
				return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
			}
			if candidateReference == reference {
				match, matches = candidate, matches+1
			}
		}
		if page.NextCursor == nil {
			switch matches {
			case 0:
				return SessionInfo{}, &SessionResolutionError{Code: "not_found"}
			case 1:
				return match, nil
			default:
				return SessionInfo{}, &SessionResolutionError{Code: "ambiguous"}
			}
		}
		if *page.NextCursor == "" || len(*page.NextCursor) > maximumSessionListCursor || seenCursors[*page.NextCursor] {
			return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
		}
		seenCursors[*page.NextCursor] = true
		value := *page.NextCursor
		cursor = &value
	}
	return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
}
