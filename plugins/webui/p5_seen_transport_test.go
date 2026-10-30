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
