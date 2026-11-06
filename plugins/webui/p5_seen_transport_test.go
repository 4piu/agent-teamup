package webui

import (
	"net/http"
	"testing"
)

func TestP5SeenIsAllowedPassiveAndRetiredMailboxRoutesAreRefused(t *testing.T) {
	seen := "/v1/members/mem_test/inbox:seen"
	if _, ok := browserRouteAllowed(http.MethodPost, seen, ""); !ok || !passiveBrowserWrite(http.MethodPost, seen) {
		t.Fatal("Seen must be an allowed passive write")
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/members/mem_test/inbox:acknowledge"},
		{http.MethodGet, "/v1/members/mem_test/inbox/summary"},
		{http.MethodGet, "/v1/members/mem_test/notices/ntc_test"},
		{http.MethodGet, "/v1/members/mem_test/room-actions"},
	} {
		if _, ok := browserRouteAllowed(tc.method, tc.path, ""); ok {
			t.Fatalf("allowed retired route %s %s", tc.method, tc.path)
		}
		if passiveBrowserWrite(tc.method, tc.path) {
			t.Fatalf("classified retired route passive: %s", tc.path)
		}
	}
}

func TestReadscrollSeenThroughIsAllowedAndCountsAsUse(t *testing.T) {
	route := "/v1/members/mem_test/inbox:seen-through"
	if stream, allowed := browserRouteAllowed(http.MethodPost, route, ""); stream || !allowed {
		t.Fatal("seen-through must be admitted as an ordinary request")
	}
	if passiveBrowserWrite(http.MethodPost, route) {
		t.Fatal("explicit mark-all click must count as use")
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if _, allowed := browserRouteAllowed(method, route, ""); allowed {
			t.Fatalf("allowed %s seen-through", method)
		}
	}
}
