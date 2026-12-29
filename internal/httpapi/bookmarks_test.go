package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestBookmarkHTTPIdempotenceAndOwnership(t *testing.T) {
	f := newMailboxAPIFixture(t)
	message := admitMailboxMessage(t, f, "bookmark").Message.ID
	list := "/v1/members/" + f.humanID + "/bookmarks"
	item := list + "/" + message
	first := f.api.request(http.MethodPut, item, "", f.operator, nil)
	if first.Code != http.StatusOK {
		t.Fatalf("add bookmark: %d %s", first.Code, first.Body)
	}
	assertContractSchema(t, "/components/schemas/BookmarkResult", first.Body.Bytes())
	second := f.api.request(http.MethodPut, item, "", f.operator, nil)
	if second.Code != http.StatusOK || second.Body.String() != first.Body.String() {
		t.Fatalf("repeated add: %d %s, want %s", second.Code, second.Body, first.Body)
	}
	for _, check := range []struct{ method, path string }{
		{http.MethodPut, item}, {http.MethodDelete, item}, {http.MethodGet, list},
	} {
		if response := f.api.request(check.method, check.path, "", f.agentHandle, nil); response.Code != http.StatusForbidden {
			t.Fatalf("another member's %s %s: %d %s", check.method, check.path, response.Code, response.Body)
		}
	}
	page := f.api.request(http.MethodGet, list, "", f.operator, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `"bookmarked":true`) {
		t.Fatalf("bookmark page: %d %s", page.Code, page.Body)
	}
	assertContractSchema(t, "/components/schemas/BookmarkPage", page.Body.Bytes())
	for _, query := range []string{"?limit=0", "?limit=101", "?limit=1&limit=2", "?before=", "?before=bad"} {
		response := f.api.request(http.MethodGet, list+query, "", f.operator, nil)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"input_invalid"`) {
			t.Fatalf("list %s: %d %s", query, response.Code, response.Body)
		}
	}

	for range 2 {
		if response := f.api.request(http.MethodDelete, item, "", f.operator, nil); response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("remove bookmark: %d %s", response.Code, response.Body)
		}
	}
}

func TestBookmarkAppearsInQuestionBatchPage(t *testing.T) {
	f := newMailboxAPIFixture(t)
	id := askBatchHTTP(t, f, "bookmarked-question", qaBatchJSON(f)).Message.ID
	item := "/v1/members/" + f.humanID + "/bookmarks/" + id
	if result := f.api.request(http.MethodPut, item, "", f.operator, nil); result.Code != http.StatusOK {
		t.Fatalf("bookmark question: %d %s", result.Code, result.Body)
	}
	page := f.api.request(http.MethodGet, "/v1/members/"+f.humanID+"/question-batches", "", f.operator, nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `"bookmarked":true`) {
		t.Fatalf("question batch page: %d %s", page.Code, page.Body)
	}
	assertContractSchema(t, "/components/schemas/QuestionBatchPage", page.Body.Bytes())
}
