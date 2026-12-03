package webui

import (
	"io"
	"net/http"
	"testing"
)

func TestBatchGetMessagesProxyForwardsExactQuery(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := signInBrowser(t, running)
	const query = "message_ids=msg_z%2Cmsg_a,msg_b"
	request := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/messages:batch-get", cookie, nil)
	request.URL.RawQuery = "tab=" + testTabID + "&" + query + "&load=" + testLoadID
	request.Header.Set("Origin", running.origin)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != query {
		t.Fatalf("batch proxy = %d %q, want 200 %q", response.StatusCode, body, query)
	}
}
