package webui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The core accepts search text up to 8 KiB; percent-encoded, the most
// escape-heavy such query must still pass the launcher's 32 KiB header limit
// together with the ordinary history filters.
func TestLauncherPassesAnEscapeHeavyMaximumSearch(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := bootstrapBrowser(t, running)
	q := strings.Repeat("\"&é", 8192/4)
	if len(q) > 8192 {
		t.Fatalf("query is %d bytes", len(q))
	}
	target := running.baseURL + "/api/v1/messages?channel_id=chn_00000000000000000000000000&sender_member_id=mem_00000000000000000000000000&priority=normal&limit=50&at_or_before_sequence=123456789&q=" + url.QueryEscape(q)
	request := browserRequest(t, http.MethodGet, target, cookie, nil)
	request.Header.Set("Origin", running.origin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	fixture.intentMu.Lock()
	searches := append([]string{}, fixture.searches...)
	fixture.intentMu.Unlock()
	if response.StatusCode != http.StatusOK || len(searches) != 1 || searches[0] != q {
		t.Fatalf("status=%d url bytes=%d searches=%d", response.StatusCode, len(target), len(searches))
	}
}
