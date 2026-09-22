package copilotacp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureSessionIDTwo = "22222222-2222-4222-8222-222222222222"

func TestNativeConversationReferenceUsesProjectionContract(t *testing.T) {
	wantHash := sha256.Sum256([]byte(AdapterID + "\x00" + SubjectNamespace + "\x00" + fixtureSessionID))
	want := "sha256:" + hex.EncodeToString(wantHash[:])
	got, err := NativeConversationReference(fixtureSessionID)
	if err != nil || got != want {
		t.Fatalf("reference=%q want=%q err=%v", got, want, err)
	}
	if _, err = NativeConversationReference("private-invalid-locator"); err == nil || strings.Contains(err.Error(), "private-invalid-locator") {
		t.Fatalf("unsafe invalid identity error: %v", err)
	}
}

func TestResolveSessionReferenceExhaustsCatalog(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	reference, _ := NativeConversationReference(fixtureSessionIDTwo)
	pages := 0
	resolved, err := resolveSessionReference(context.Background(), workspace, reference, func(_ context.Context, cwd string, cursor *string) (sessionListPage, error) {
		if cwd != workspace {
			t.Fatalf("cwd=%q", cwd)
		}
		pages++
		if cursor == nil {
			next := "page-two"
			return sessionListPage{Sessions: []SessionInfo{{ID: fixtureSessionID, CWD: workspace}}, NextCursor: &next}, nil
		}
		if *cursor != "page-two" {
			t.Fatalf("cursor=%q", *cursor)
		}
		return sessionListPage{Sessions: []SessionInfo{{ID: fixtureSessionIDTwo, CWD: workspace}}}, nil
	})
	if err != nil || resolved.ID != fixtureSessionIDTwo || pages != 2 {
		t.Fatalf("resolved=%#v pages=%d err=%v", resolved, pages, err)
	}
}

func TestResolveSessionReferenceRejectsInvalidCatalogAndSelectorOutcomes(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	reference, _ := NativeConversationReference(fixtureSessionID)
	tests := []struct {
		name string
		page sessionListPage
		code string
	}{
		{name: "missing", page: sessionListPage{}, code: "not_found"},
		{name: "wrong workspace", page: sessionListPage{Sessions: []SessionInfo{{ID: fixtureSessionID, CWD: filepath.Dir(workspace)}}}, code: "invalid_catalog"},
		{name: "invalid id", page: sessionListPage{Sessions: []SessionInfo{{ID: "secret-bad-id", CWD: workspace}}}, code: "invalid_catalog"},
		{name: "duplicate id", page: sessionListPage{Sessions: []SessionInfo{{ID: fixtureSessionID, CWD: workspace}, {ID: fixtureSessionID, CWD: workspace}}}, code: "invalid_catalog"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := resolveSessionReference(context.Background(), workspace, reference, func(context.Context, string, *string) (sessionListPage, error) {
				return test.page, nil
			})
			failure, ok := AsSessionResolutionError(err)
			if !ok || failure.Code != test.code || strings.Contains(err.Error(), "secret-bad-id") {
				t.Fatalf("failure=%#v err=%v", failure, err)
			}
		})
	}
}

func TestResolveSessionReferenceRejectsCursorCycle(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	reference, _ := NativeConversationReference(fixtureSessionID)
	next := "same"
	_, err := resolveSessionReference(context.Background(), workspace, reference, func(context.Context, string, *string) (sessionListPage, error) {
		return sessionListPage{NextCursor: &next}, nil
	})
	failure, ok := AsSessionResolutionError(err)
	if !ok || failure.Code != "invalid_catalog" {
		t.Fatalf("failure=%#v err=%v", failure, err)
	}
}

func TestResolveSessionReferencePropagatesProviderError(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	reference, _ := NativeConversationReference(fixtureSessionID)
	want := errors.New("provider stopped")
	_, err := resolveSessionReference(context.Background(), workspace, reference, func(context.Context, string, *string) (sessionListPage, error) {
		return sessionListPage{}, want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err=%v", err)
	}
}
