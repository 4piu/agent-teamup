package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

const (
	// AdapterID and SubjectNamespace are part of the public native-conversation
	// reference contract. Keep them in the adapter so reference derivation and
	// catalog resolution cannot silently disagree with the manager.
	AdapterID        = "codex-app-server"
	SubjectNamespace = "codex-root"

	threadListPageSize       = 128
	maximumThreadPages       = 128
	maximumThreads           = threadListPageSize * maximumThreadPages
	maximumThreadCursorBytes = 2 << 10
)

var enrollmentRootSources = []string{"cli", "vscode", "exec", "appServer"}

type ThreadResolutionCode string

const (
	ThreadReferenceNotFound  ThreadResolutionCode = "not_found"
	ThreadReferenceAmbiguous ThreadResolutionCode = "ambiguous"
)

// ThreadResolutionError reports a definite, pre-effect selector failure. It
// deliberately contains no native locator or catalog data.
type ThreadResolutionError struct {
	Code ThreadResolutionCode
}

func (e *ThreadResolutionError) Error() string {
	switch e.Code {
	case ThreadReferenceNotFound:
		return "native conversation reference was not found"
	case ThreadReferenceAmbiguous:
		return "native conversation reference was not unique"
	default:
		return "native conversation reference could not be resolved"
	}
}

func AsThreadResolutionError(err error) (*ThreadResolutionError, bool) {
	var target *ThreadResolutionError
	return target, errors.As(err, &target)
}

// NativeConversationReference derives the stable public reference for an
// exact Codex root thread. The raw locator is never returned in an error.
func NativeConversationReference(threadID string) (string, error) {
	if !canonicalID.MatchString(threadID) {
		return "", errors.New("invalid exact native conversation identity")
	}
	sum := sha256.Sum256([]byte(AdapterID + "\x00" + SubjectNamespace + "\x00" + threadID))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type threadListPage struct {
	Data       []json.RawMessage `json:"data"`
	NextCursor *string           `json:"nextCursor"`
}

type threadPageFetcher func(context.Context, string, *string) (threadListPage, error)

// ResolveThreadReference consumes the complete bounded workspace catalog and
// returns the one pinned root thread matching reference. It never resumes or
// otherwise mutates the selected thread.
func (c *Controller) ResolveThreadReference(ctx context.Context, cwd, reference string) (Thread, error) {
	return resolveThreadReferenceVersion(ctx, cwd, reference, c.version(), func(ctx context.Context, cwd string, cursor *string) (threadListPage, error) {
		var response threadListPage
		if err := c.call(ctx, "thread/list", threadListParameters(cwd, cursor), &response, false); err != nil {
			return threadListPage{}, err
		}
		return response, nil
	})
}

func threadListParameters(cwd string, cursor *string) map[string]any {
	params := map[string]any{
		"archived":       false,
		"cwd":            cwd,
		"limit":          threadListPageSize,
		"sortDirection":  "desc",
		"sortKey":        "created_at",
		"sourceKinds":    append([]string(nil), enrollmentRootSources...),
		"useStateDbOnly": false,
	}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	return params
}

func resolveThreadReference(ctx context.Context, cwd, reference string, fetch threadPageFetcher) (Thread, error) {
	return resolveThreadReferenceVersion(ctx, cwd, reference, PinnedVersion, fetch)
}

func resolveThreadReferenceVersion(ctx context.Context, cwd, reference, expectedVersion string, fetch threadPageFetcher) (Thread, error) {
	if err := validateCanonicalDirectory(cwd); err != nil {
		return Thread{}, errors.New("thread catalog cwd must be canonical and absolute")
	}
	if !validNativeConversationReference(reference) {
		return Thread{}, errors.New("native conversation reference is invalid")
	}
	if fetch == nil {
		return Thread{}, errors.New("thread catalog fetcher is required")
	}

	var cursor *string
	seenCursors := make(map[string]struct{})
	seenThreads := make(map[string]struct{})
	total := 0
	var matched Thread
	matchCount := 0
	for pageNumber := 0; pageNumber < maximumThreadPages; pageNumber++ {
		page, err := fetch(ctx, cwd, cursor)
		if err != nil {
			return Thread{}, err
		}
		if page.Data == nil {
			return Thread{}, threadCatalogProtocolError("thread catalog page is missing data")
		}
		if len(page.Data) > threadListPageSize || len(page.Data) > maximumThreads-total {
			return Thread{}, threadCatalogProtocolError("thread catalog exceeds adapter bound")
		}
		for _, raw := range page.Data {
			thread, err := decodeThreadListItemVersion(raw, cwd, expectedVersion)
			if err != nil {
				return Thread{}, err
			}
			candidateReference, err := NativeConversationReference(thread.ID)
			if err != nil {
				return Thread{}, threadCatalogProtocolError("thread catalog contains an invalid identity")
			}
			_, duplicate := seenThreads[thread.ID]
			if duplicate {
				if candidateReference == reference {
					return Thread{}, &ThreadResolutionError{Code: ThreadReferenceAmbiguous}
				}
				return Thread{}, threadCatalogProtocolError("thread catalog contains a duplicate entry")
			}
			seenThreads[thread.ID] = struct{}{}
			total++
			if candidateReference != reference {
				continue
			}
			matchCount++
			if matchCount > 1 {
				return Thread{}, &ThreadResolutionError{Code: ThreadReferenceAmbiguous}
			}
			matched = thread
		}

		if page.NextCursor == nil {
			if matchCount == 0 {
				return Thread{}, &ThreadResolutionError{Code: ThreadReferenceNotFound}
			}
			if matched.Model == nil || matched.ReasoningEffort == nil {
				return Thread{}, threadCatalogProtocolError("matching native conversation has incomplete settings")
			}
			return matched, nil
		}
		if total >= maximumThreads {
			return Thread{}, threadCatalogProtocolError("thread catalog exceeds adapter bound")
		}
		next := *page.NextCursor
		if next == "" || len(next) > maximumThreadCursorBytes || containsNUL(next) {
			return Thread{}, threadCatalogProtocolError("thread catalog has an invalid pagination cursor")
		}
		if _, duplicate := seenCursors[next]; duplicate {
			return Thread{}, threadCatalogProtocolError("thread catalog repeated a pagination cursor")
		}
		seenCursors[next] = struct{}{}
		cursor = &next
	}
	return Thread{}, threadCatalogProtocolError("thread catalog pagination exceeds adapter bound")
}

func decodeThreadListItem(raw json.RawMessage, cwd string) (Thread, error) {
	return decodeThreadListItemVersion(raw, cwd, PinnedVersion)
}

func decodeThreadListItemVersion(raw json.RawMessage, cwd, expectedVersion string) (Thread, error) {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return Thread{}, threadCatalogProtocolError("thread catalog contains an invalid entry")
	}
	for _, required := range []string{"cliVersion", "createdAt", "cwd", "ephemeral", "id", "modelProvider", "preview", "projectId", "sessionId", "source", "status", "turns", "updatedAt"} {
		if _, present := fields[required]; !present {
			return Thread{}, threadCatalogProtocolError("thread catalog contains an incomplete entry")
		}
	}
	thread, err := decodeThreadVersion(raw, "", cwd, expectedVersion)
	if err != nil {
		return Thread{}, threadCatalogProtocolError("thread catalog contains an invalid entry")
	}
	return thread, nil
}

func validNativeConversationReference(reference string) bool {
	if len(reference) != len("sha256:")+sha256.Size*2 || reference[:len("sha256:")] != "sha256:" {
		return false
	}
	for _, character := range reference[len("sha256:"):] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func threadCatalogProtocolError(message string) error {
	return &ControllerError{Kind: ErrorProtocol, Method: "thread/list", Message: message, DefiniteNoEffect: true}
}

func containsNUL(value string) bool {
	for index := 0; index < len(value); index++ {
		if value[index] == 0 {
			return true
		}
	}
	return false
}
