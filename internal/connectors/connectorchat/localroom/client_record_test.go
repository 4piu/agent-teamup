package localroom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestClientRecordPreservesBodyAndRevisionOn204And409(t *testing.T) {
	for _, status := range []int{200, 204, 409} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
				t.Error("record request was not passive")
			}
			w.Header().Set("Teamup-Revision", "7")
			w.WriteHeader(status)
			if status == 200 {
				_, _ = w.Write([]byte(" {\"x\": 1} \n"))
			}
			if status == 409 {
				_, _ = w.Write([]byte(`{"error":{"code":"revision_conflict","message":"changed"}}`))
			}
		}))
		client := server.Client()
		client.Transport = &recordTestTransport{base: client.Transport, origin: server.URL}
		var result rawResponse
		err := request(connectorchat.Passive(context.Background()), client, "GET", "/record", nil, "handle", nil, &result)
		if result.Status != status || result.Headers.Get("Teamup-Revision") != "7" {
			t.Fatalf("status=%d response=%+v", status, result)
		}
		if status == 200 && string(result.Body) != " {\"x\": 1} \n" {
			t.Fatal(string(result.Body))
		}
		if status == 409 && APIErrorCode(err) != "revision_conflict" {
			t.Fatal(err)
		}
		if status != 409 && err != nil {
			t.Fatal(err)
		}
		server.Close()
	}
}

type recordTestTransport struct {
	base   http.RoundTripper
	origin string
}

func (t *recordTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.URL.Host = strings.TrimPrefix(t.origin, "http://")
	return t.base.RoundTrip(copy)
}
