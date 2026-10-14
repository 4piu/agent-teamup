package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListSessionsReadsOneProviderPage(t *testing.T) {
	const workspace = "/tmp/opencode-work"
	const root = "ses_0123456789abcdefghijklmnop"
	bodies := map[string]string{
		"": `{"data":[` +
			`{"id":"` + root + `","projectID":"p","title":"Fix the flaky test","time":{"created":1760000000000,"updated":1760000123456},"location":{"directory":"` + workspace + `"},"additive":{"field":true}},` +
			`{"id":"ses_child0123456789abcdef","parentID":"` + root + `","projectID":"p","time":{"created":1760000000000},"location":{"directory":"` + workspace + `"}},` +
			`{"id":"ses_other0123456789abcdef","projectID":"p","time":{"updated":1},"location":{"directory":"` + workspace + `/sub"}}` +
			`],"cursor":{"previous":null,"next":"page-2"}}`,
		"page-2": `{"data":[],"cursor":{"previous":"page-1","next":""}}`,
	}
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/session" {
			http.NotFound(writer, request)
			return
		}
		queries = append(queries, request.URL.RawQuery)
		query := request.URL.Query()
		if query.Get("directory") != workspace || query.Get("limit") != "50" || query.Get("order") != "desc" {
			http.Error(writer, "bad query", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(bodies[query.Get("cursor")]))
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	first, err := controller.ListSessions(context.Background(), nil)
	if err != nil || len(first.Sessions) != 3 || first.NextCursor == nil || *first.NextCursor != "page-2" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if row := first.Sessions[0]; row.ID != root || row.Title != "Fix the flaky test" || row.UpdatedAt.UnixMilli() != 1760000123456 || !row.AdoptableRoot(workspace) {
		t.Fatalf("root row=%+v", row)
	}
	if first.Sessions[1].AdoptableRoot(workspace) || first.Sessions[2].AdoptableRoot(workspace) {
		t.Fatalf("child or other-folder row is adoptable: %+v", first.Sessions)
	}
	if first.Sessions[1].UpdatedAt.UnixMilli() != 1760000000000 {
		t.Fatalf("created time was not the fallback: %+v", first.Sessions[1])
	}
	cursor := "page-2"
	last, err := controller.ListSessions(context.Background(), &cursor)
	if err != nil || len(last.Sessions) != 0 || last.NextCursor != nil {
		t.Fatalf("last=%+v err=%v", last, err)
	}
	if len(queries) != 2 {
		t.Fatalf("queries=%v", queries)
	}
}

func TestListSessionsRefusesMalformedPages(t *testing.T) {
	for name, body := range map[string]string{
		"no data":    `{"cursor":{"next":null}}`,
		"no time":    `{"data":[{"id":"ses_0123456789abcdefghijklmnop","location":{"directory":"/w"}}],"cursor":{}}`,
		"no folder":  `{"data":[{"id":"ses_0123456789abcdefghijklmnop","time":{"updated":1}}],"cursor":{}}`,
		"extra root": `{"data":[],"cursor":{},"total":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(body))
			}))
			defer server.Close()
			parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
			if err != nil {
				t.Fatal(err)
			}
			controller := &Controller{workspace: "/w", baseURL: parsed, password: "secret", client: server.Client()}
			if page, err := controller.ListSessions(context.Background(), nil); err == nil {
				t.Fatalf("accepted %s: %+v", body, page)
			}
		})
	}
}
