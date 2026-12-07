package httpapi

import (
	"net/http"
	"testing"
)

func TestRemovedBackfillRouteReturnsNotFound(t *testing.T) {
	f := newMailboxAPIFixture(t)
	for _, path := range []string{"/v1/operator/mentions-backfill", "/v1/operator/mentions-backfill?force=true"} {
		r := f.api.request(http.MethodPost, path, `{"mode":"dry_run","mapping":[]}`, f.operator, nil)
		if r.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d body=%s", path, r.Code, r.Body.String())
		}
	}
}
