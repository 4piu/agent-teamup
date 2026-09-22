package codex

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestNativeConversationReferenceUsesProjectionContract(t *testing.T) {
	id := "00000000-0000-7000-8000-000000000042"
	wantHash := sha256.Sum256([]byte("codex-app-server\x00codex-root\x00" + id))
	want := "sha256:" + hex.EncodeToString(wantHash[:])
	got, err := NativeConversationReference(id)
	if err != nil || got != want {
		t.Fatalf("reference=%q want=%q err=%v", got, want, err)
	}
	if _, err = NativeConversationReference("private-invalid-locator"); err == nil || strings.Contains(err.Error(), "private-invalid-locator") {
		t.Fatalf("invalid locator was accepted or leaked: %v", err)
	}
}

func TestResolveThreadReferenceConsumesEveryPageAndFindsUniqueMatch(t *testing.T) {
	workspace := privateDir(t)
	targetID := "00000000-0000-7000-8000-000000000042"
	targetReference := mustThreadReference(t, targetID)
	calls := 0
	thread, err := resolveThreadReference(context.Background(), workspace, targetReference, func(_ context.Context, gotWorkspace string, cursor *string) (threadListPage, error) {
		calls++
		if gotWorkspace != workspace {
			t.Fatalf("workspace=%q", gotWorkspace)
		}
		switch calls {
		case 1:
			if cursor != nil {
				t.Fatalf("first cursor=%v", cursor)
			}
			next := "page-two"
			return threadListPage{Data: []json.RawMessage{catalogThread(t, workspace, "00000000-0000-7000-8000-000000000041", "active", "cli", true)}, NextCursor: &next}, nil
		case 2:
			if cursor == nil || *cursor != "page-two" {
				t.Fatalf("second cursor=%v", cursor)
			}
			return threadListPage{Data: []json.RawMessage{catalogThread(t, workspace, targetID, "notLoaded", "appServer", true)}}, nil
		default:
			t.Fatalf("unexpected page %d", calls)
			return threadListPage{}, nil
		}
	})
	if err != nil || thread.ID != targetID || thread.Status.Type != "notLoaded" || thread.Model == nil || *thread.Model != "fixture-model" || calls != 2 {
		t.Fatalf("thread=%+v calls=%d err=%v", thread, calls, err)
	}
}

func TestResolveThreadReferenceDoesNotHideMalformedLaterPage(t *testing.T) {
	workspace := privateDir(t)
	targetID := "00000000-0000-7000-8000-000000000042"
	targetReference := mustThreadReference(t, targetID)
	calls := 0
	_, err := resolveThreadReference(context.Background(), workspace, targetReference, func(_ context.Context, _ string, _ *string) (threadListPage, error) {
		calls++
		if calls == 1 {
			next := "later"
			return threadListPage{Data: []json.RawMessage{catalogThread(t, workspace, targetID, "idle", "cli", true)}, NextCursor: &next}, nil
		}
		return threadListPage{Data: []json.RawMessage{json.RawMessage(`null`)}}, nil
	})
	assertThreadProtocolError(t, err)
	if calls != 2 || strings.Contains(err.Error(), targetID) {
		t.Fatalf("calls=%d error leaked locator: %v", calls, err)
	}
}

func TestResolveThreadReferenceMissingAndDuplicateAreDefiniteSelectors(t *testing.T) {
	workspace := privateDir(t)
	targetID := "00000000-0000-7000-8000-000000000042"
	targetReference := mustThreadReference(t, targetID)

	_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(threadListPage{Data: []json.RawMessage{
		catalogThread(t, workspace, "00000000-0000-7000-8000-000000000041", "idle", "cli", true),
	}}))
	resolution, ok := AsThreadResolutionError(err)
	if !ok || resolution.Code != ThreadReferenceNotFound || strings.Contains(err.Error(), targetID) {
		t.Fatalf("missing resolution=%+v err=%v", resolution, err)
	}

	duplicate := catalogThread(t, workspace, targetID, "idle", "cli", true)
	_, err = resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(threadListPage{Data: []json.RawMessage{duplicate, duplicate}}))
	resolution, ok = AsThreadResolutionError(err)
	if !ok || resolution.Code != ThreadReferenceAmbiguous || strings.Contains(err.Error(), targetID) {
		t.Fatalf("duplicate resolution=%+v err=%v", resolution, err)
	}
}

func TestResolveThreadReferenceAcceptsActiveAndNotLoadedTargets(t *testing.T) {
	for _, status := range []string{"active", "notLoaded"} {
		t.Run(status, func(t *testing.T) {
			workspace := privateDir(t)
			id := "00000000-0000-7000-8000-000000000042"
			thread, err := resolveThreadReference(context.Background(), workspace, mustThreadReference(t, id), staticThreadPages(threadListPage{Data: []json.RawMessage{
				catalogThread(t, workspace, id, status, "vscode", true),
			}}))
			if err != nil || thread.Status.Type != status {
				t.Fatalf("thread=%+v err=%v", thread, err)
			}
		})
	}
}

func TestResolveThreadReferenceRejectsMalformedCatalogWithoutLocatorLeak(t *testing.T) {
	workspace := privateDir(t)
	targetID := "00000000-0000-7000-8000-000000000042"
	targetReference := mustThreadReference(t, targetID)
	valid := catalogThreadMap(workspace, targetID, "idle", "cli", true)

	tests := map[string]threadListPage{
		"missing data": {},
		"null item":    {Data: []json.RawMessage{json.RawMessage(`null`)}},
		"missing turns": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			delete(value, "turns")
		})}},
		"wrong version": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			value["cliVersion"] = "0.153.40"
		})}},
		"wrong workspace": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			value["cwd"] = privateDir(t)
		})}},
		"child": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			value["parentThreadId"] = "00000000-0000-7000-8000-000000000099"
		})}},
		"unsupported source": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			value["source"] = "subAgent"
		})}},
		"invalid status": {Data: []json.RawMessage{mutateCatalogThread(t, valid, func(value map[string]any) {
			value["status"] = map[string]any{"type": "mystery"}
		})}},
	}
	for name, page := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(page))
			assertThreadProtocolError(t, err)
			if strings.Contains(err.Error(), targetID) {
				t.Fatalf("error leaked locator: %v", err)
			}
		})
	}

	incomplete := catalogThread(t, workspace, targetID, "idle", "cli", false)
	_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(threadListPage{Data: []json.RawMessage{incomplete}}))
	assertThreadProtocolError(t, err)
}

func TestResolveThreadReferenceRejectsCatalogBounds(t *testing.T) {
	workspace := privateDir(t)
	targetID := "00000000-0000-7000-8000-000000000042"
	targetReference := mustThreadReference(t, targetID)
	one := catalogThread(t, workspace, "00000000-0000-7000-8000-000000000041", "idle", "cli", true)

	t.Run("page size", func(t *testing.T) {
		items := make([]json.RawMessage, threadListPageSize+1)
		for index := range items {
			items[index] = one
		}
		_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(threadListPage{Data: items}))
		assertThreadProtocolError(t, err)
	})

	for name, cursor := range map[string]string{
		"empty cursor":     "",
		"oversized cursor": strings.Repeat("x", maximumThreadCursorBytes+1),
		"nul cursor":       "page\x00two",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(threadListPage{Data: []json.RawMessage{}, NextCursor: &cursor}))
			assertThreadProtocolError(t, err)
		})
	}

	t.Run("repeated cursor", func(t *testing.T) {
		cursor := "same"
		_, err := resolveThreadReference(context.Background(), workspace, targetReference, staticThreadPages(
			threadListPage{Data: []json.RawMessage{}, NextCursor: &cursor},
			threadListPage{Data: []json.RawMessage{}, NextCursor: &cursor},
		))
		assertThreadProtocolError(t, err)
	})

	t.Run("page count", func(t *testing.T) {
		calls := 0
		_, err := resolveThreadReference(context.Background(), workspace, targetReference, func(_ context.Context, _ string, _ *string) (threadListPage, error) {
			calls++
			cursor := fmt.Sprintf("page-%d", calls)
			return threadListPage{Data: []json.RawMessage{}, NextCursor: &cursor}, nil
		})
		assertThreadProtocolError(t, err)
		if calls != maximumThreadPages {
			t.Fatalf("calls=%d want=%d", calls, maximumThreadPages)
		}
	})
}

func TestThreadListParametersSelectExactWorkspaceAndEveryRootSource(t *testing.T) {
	cursor := "opaque"
	got := threadListParameters("/canonical/workspace", &cursor)
	want := map[string]any{
		"archived": false, "cwd": "/canonical/workspace", "limit": threadListPageSize,
		"sortDirection": "desc", "sortKey": "created_at",
		"sourceKinds":    []string{"cli", "vscode", "exec", "appServer"},
		"useStateDbOnly": false, "cursor": "opaque",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("params=%#v want=%#v", got, want)
	}
}

func TestControllerResolveThreadReferenceUsesThreadListWireContract(t *testing.T) {
	workspace := privateDir(t)
	id := "00000000-0000-7000-8000-000000000042"
	item := catalogThread(t, workspace, id, "notLoaded", "cli", true)
	requestReader, requestWriter := io.Pipe()
	responseReader, responseWriter := io.Pipe()
	t.Cleanup(func() {
		_ = requestWriter.Close()
		_ = requestReader.Close()
		_ = responseWriter.Close()
		_ = responseReader.Close()
	})
	controller := &Controller{
		transport: newLineTransport(responseReader, requestWriter),
		nextID:    1,
		pending:   make(map[string]chan pendingResponse),
		notify:    make(chan struct{}),
		observed:  make(map[string]ControllerObservation),
	}
	go controller.readLoop()
	serverResult := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(requestReader).ReadBytes('\n')
		if err != nil {
			serverResult <- err
			return
		}
		var request struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err = json.Unmarshal(line, &request); err != nil {
			serverResult <- err
			return
		}
		if request.ID != 1 || request.Method != "thread/list" || request.Params["cwd"] != workspace || request.Params["sortKey"] != "created_at" || request.Params["archived"] != false {
			serverResult <- fmt.Errorf("unexpected request: %#v", request)
			return
		}
		sources, ok := request.Params["sourceKinds"].([]any)
		if !ok || len(sources) != 4 || sources[0] != "cli" || sources[3] != "appServer" {
			serverResult <- fmt.Errorf("unexpected root sources: %#v", request.Params["sourceKinds"])
			return
		}
		response, err := json.Marshal(map[string]any{
			"id": request.ID,
			"result": map[string]any{
				"data":       []json.RawMessage{item},
				"nextCursor": nil,
			},
		})
		if err == nil {
			_, err = responseWriter.Write(append(response, '\n'))
		}
		serverResult <- err
	}()

	thread, err := controller.ResolveThreadReference(testContext(t), workspace, mustThreadReference(t, id))
	if err != nil || thread.ID != id {
		t.Fatalf("thread=%+v err=%v", thread, err)
	}
	if err = <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestResolveThreadReferenceValidatesInputsBeforeFetch(t *testing.T) {
	called := false
	fetch := func(context.Context, string, *string) (threadListPage, error) {
		called = true
		return threadListPage{}, errors.New("should not run")
	}
	workspace := privateDir(t)
	for _, reference := range []string{"", "sha256:abc", "sha256:" + strings.Repeat("A", 64)} {
		if _, err := resolveThreadReference(context.Background(), workspace, reference, fetch); err == nil {
			t.Fatalf("invalid reference accepted: %q", reference)
		}
	}
	if called {
		t.Fatal("provider fetch ran for invalid reference")
	}
}

func staticThreadPages(pages ...threadListPage) threadPageFetcher {
	index := 0
	return func(context.Context, string, *string) (threadListPage, error) {
		if index >= len(pages) {
			return threadListPage{}, errors.New("unexpected catalog page")
		}
		page := pages[index]
		index++
		return page, nil
	}
}

func catalogThread(t *testing.T, workspace, id, status, source string, completeSettings bool) json.RawMessage {
	t.Helper()
	value := catalogThreadMap(workspace, id, status, source, completeSettings)
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func catalogThreadMap(workspace, id, status, source string, completeSettings bool) map[string]any {
	value := map[string]any{
		"id": id, "sessionId": id, "cliVersion": PinnedVersion, "cwd": workspace,
		"source": source, "parentThreadId": nil, "status": map[string]any{"type": status}, "turns": []any{},
		"createdAt": int64(1), "updatedAt": int64(2), "ephemeral": false,
		"modelProvider": "openai", "preview": "private preview", "projectId": nil,
	}
	if completeSettings {
		value["model"] = "fixture-model"
		value["reasoningEffort"] = "low"
	} else {
		value["model"] = nil
		value["reasoningEffort"] = nil
	}
	return value
}

func mutateCatalogThread(t *testing.T, original map[string]any, mutate func(map[string]any)) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var clone map[string]any
	if err = json.Unmarshal(encoded, &clone); err != nil {
		t.Fatal(err)
	}
	mutate(clone)
	encoded, err = json.Marshal(clone)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func mustThreadReference(t *testing.T, id string) string {
	t.Helper()
	reference, err := NativeConversationReference(id)
	if err != nil {
		t.Fatal(err)
	}
	return reference
}

func assertThreadProtocolError(t *testing.T, err error) {
	t.Helper()
	native, ok := AsControllerError(err)
	if !ok || native.Kind != ErrorProtocol || native.Method != "thread/list" || !native.DefiniteNoEffect || native.OutcomeUnknown {
		t.Fatalf("protocol error=%+v err=%v", native, err)
	}
}
