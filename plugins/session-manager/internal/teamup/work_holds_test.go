package teamup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

const testService = "svc_manager"

// holdServer is a scripted fake: each request gets the next response.
type holdServer struct {
	t         *testing.T
	responses []holdResponse
	requests  []*http.Request
}

type holdResponse struct {
	status int
	body   string
	err    error
}

func (server *holdServer) client() *Client {
	return &Client{document: Bootstrap{ServiceID: testService, SessionHandle: "handle"}, http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		server.requests = append(server.requests, request)
		if len(server.responses) == 0 {
			server.t.Fatalf("unexpected request %s %s", request.Method, request.URL)
		}
		next := server.responses[0]
		server.responses = server.responses[1:]
		if next.err != nil {
			return nil, next.err
		}
		return &http.Response{StatusCode: next.status, Body: io.NopCloser(strings.NewReader(next.body)), Header: http.Header{}}, nil
	})}}
}

func holdJSON(service, id, released string) string {
	return `{"service_id":"` + service + `","hold_id":"` + id + `","created_at":"2026-10-09T00:00:00Z","released_at":` + released + `}`
}

func TestOpenWorkHoldStatusesAndValidation(t *testing.T) {
	ctx := context.Background()
	server := &holdServer{t: t, responses: []holdResponse{
		{status: 201, body: holdJSON(testService, "res:cmd_a", "null")},
		{status: 200, body: holdJSON(testService, "res:cmd_a", "null")},
	}}
	client := server.client()
	if hold, created, err := client.OpenWorkHold(ctx, "res:cmd_a"); err != nil || !created || hold.ReleasedAt != nil {
		t.Fatalf("201 = %+v %v %v", hold, created, err)
	}
	if _, created, err := client.OpenWorkHold(ctx, "res:cmd_a"); err != nil || created {
		t.Fatalf("200 = %v %v", created, err)
	}
	request := server.requests[0]
	if request.Method != http.MethodPut || request.URL.Path != "/v1/services/"+testService+"/work-holds/res:cmd_a" ||
		request.Header.Get(intentHeader) != intentPassive {
		t.Fatalf("request = %s %s intent=%q", request.Method, request.URL.Path, request.Header.Get(intentHeader))
	}

	released := &holdServer{t: t, responses: []holdResponse{{status: 409, body: `{"error":{"code":"hold_released","message":"x","details":{}}}`}}}
	_, _, err := released.client().OpenWorkHold(ctx, "res:cmd_a")
	var response *ResponseError
	if !errors.Is(err, ErrHoldReleased) || !errors.As(err, &response) || response.Status != 409 {
		t.Fatalf("409 hold_released = %v", err)
	}
	other := &holdServer{t: t, responses: []holdResponse{{status: 409, body: `{"error":{"code":"revision_conflict","message":"x","details":{}}}`}}}
	if _, _, err := other.client().OpenWorkHold(ctx, "res:cmd_a"); err == nil || errors.Is(err, ErrHoldReleased) {
		t.Fatalf("other 409 = %v", err)
	}

	for name, response := range map[string]holdResponse{
		"202":              {status: 202, body: holdJSON(testService, "res:cmd_a", "null")},
		"other service":    {status: 201, body: holdJSON("svc_other", "res:cmd_a", "null")},
		"other hold":       {status: 201, body: holdJSON(testService, "res:cmd_b", "null")},
		"released":         {status: 200, body: holdJSON(testService, "res:cmd_a", `"2026-10-09T00:00:01Z"`)},
		"missing released": {status: 201, body: `{"service_id":"` + testService + `","hold_id":"res:cmd_a","created_at":"2026-10-09T00:00:00Z"}`},
		"bad created":      {status: 201, body: `{"service_id":"` + testService + `","hold_id":"res:cmd_a","created_at":"yesterday","released_at":null}`},
	} {
		bad := &holdServer{t: t, responses: []holdResponse{response}}
		if _, _, err := bad.client().OpenWorkHold(ctx, "res:cmd_a"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	failing := &holdServer{t: t, responses: []holdResponse{{err: context.Canceled}}}
	if _, _, err := failing.client().OpenWorkHold(cancelled, "res:cmd_a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled = %v", err)
	}
}

func TestReleaseWorkHoldRequiresReleasedResponse(t *testing.T) {
	ctx := context.Background()
	ok := &holdServer{t: t, responses: []holdResponse{{status: 200, body: holdJSON(testService, "probe:p", `"2026-10-09T00:00:01Z"`)}}}
	hold, err := ok.client().ReleaseWorkHold(ctx, "probe:p")
	if err != nil || hold.ReleasedAt == nil || ok.requests[0].Method != http.MethodDelete {
		t.Fatalf("release = %+v %v", hold, err)
	}
	for name, response := range map[string]holdResponse{
		"still open":     {status: 200, body: holdJSON(testService, "probe:p", "null")},
		"201":            {status: 201, body: holdJSON(testService, "probe:p", `"2026-10-09T00:00:01Z"`)},
		"before created": {status: 200, body: holdJSON(testService, "probe:p", `"2026-10-08T00:00:00Z"`)},
		"bad timestamp":  {status: 200, body: holdJSON(testService, "probe:p", `"later"`)},
	} {
		bad := &holdServer{t: t, responses: []holdResponse{response}}
		if _, err := bad.client().ReleaseWorkHold(ctx, "probe:p"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func page(next string, ids ...string) holdResponse {
	rows := make([]string, len(ids))
	for i, id := range ids {
		rows[i] = holdJSON(testService, id, "null")
	}
	return holdResponse{status: 200, body: `{"work_holds":[` + strings.Join(rows, ",") + `],"next_cursor":` + next + `}`}
}

func TestListOpenWorkHoldsReadsEveryPage(t *testing.T) {
	ctx := context.Background()
	server := &holdServer{t: t, responses: []holdResponse{
		page(`"c1"`, "launch:a", "launch:b"),
		page(`"c2"`, "launch:c"),
		page(`null`),
	}}
	holds, err := server.client().ListOpenWorkHolds(ctx)
	if err != nil || len(holds) != 3 || holds[2].HoldID != "launch:c" {
		t.Fatalf("list = %+v %v", holds, err)
	}
	if after := server.requests[1].URL.Query().Get("after"); after != "c1" {
		t.Fatalf("second page after=%q", after)
	}
	if limit := server.requests[0].URL.Query().Get("limit"); limit != "500" {
		t.Fatalf("limit=%q", limit)
	}
	empty := &holdServer{t: t, responses: []holdResponse{page(`null`)}}
	if holds, err := empty.client().ListOpenWorkHolds(ctx); err != nil || holds == nil || len(holds) != 0 {
		t.Fatalf("empty list = %#v %v", holds, err)
	}
}

func TestListOpenWorkHoldsFailsClosed(t *testing.T) {
	ctx := context.Background()
	for name, responses := range map[string][]holdResponse{
		"missing next_cursor": {{status: 200, body: `{"work_holds":[]}`}},
		"null work_holds":     {{status: 200, body: `{"work_holds":null,"next_cursor":null}`}},
		"empty cursor":        {{status: 200, body: `{"work_holds":[],"next_cursor":""}`}},
		"out of order":        {page(`null`, "launch:b", "launch:a")},
		"duplicate across":    {page(`"c1"`, "launch:a"), page(`null`, "launch:a")},
		"repeated cursor":     {page(`"c1"`, "launch:a"), page(`"c1"`, "launch:b")},
		"released row":        {{status: 200, body: `{"work_holds":[` + holdJSON(testService, "launch:a", `"2026-10-09T00:00:01Z"`) + `],"next_cursor":null}`}},
		"other service row":   {{status: 200, body: `{"work_holds":[` + holdJSON("svc_other", "launch:a", "null") + `],"next_cursor":null}`}},
		"page error":          {page(`"c1"`, "launch:a"), {status: 503, body: `{"error":{"code":"server_stopping","message":"x","details":{}}}`}},
	} {
		server := &holdServer{t: t, responses: responses}
		holds, err := server.client().ListOpenWorkHolds(ctx)
		if !errors.Is(err, ErrIncompleteHoldList) || holds != nil {
			t.Errorf("%s: holds=%v err=%v", name, holds, err)
		}
	}
	failing := &holdServer{t: t, responses: []holdResponse{page(`"c1"`, "launch:a"), {status: 503, body: `{"error":{"code":"server_stopping","message":"x","details":{}}}`}}}
	_, err := failing.client().ListOpenWorkHolds(ctx)
	var response *ResponseError
	if !errors.As(err, &response) || response.Code != "server_stopping" {
		t.Fatalf("page error cause lost: %v", err)
	}
	cancelled := &holdServer{t: t, responses: []holdResponse{{err: context.Canceled}}}
	if _, err := cancelled.client().ListOpenWorkHolds(ctx); !errors.Is(err, ErrIncompleteHoldList) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled list = %v", err)
	}
}

func TestListOpenWorkHoldsPageBound(t *testing.T) {
	ctx := context.Background()
	responses := make([]holdResponse, 0, maxWorkHoldPages)
	for i := 1; i < maxWorkHoldPages; i++ {
		responses = append(responses, page(`"c`+itoa(i)+`"`))
	}
	responses = append(responses, page(`null`))
	exact := &holdServer{t: t, responses: responses}
	if _, err := exact.client().ListOpenWorkHolds(ctx); err != nil {
		t.Fatalf("a listing ending on page %d failed: %v", maxWorkHoldPages, err)
	}
	over := make([]holdResponse, 0, maxWorkHoldPages)
	for i := 1; i <= maxWorkHoldPages; i++ {
		over = append(over, page(`"c`+itoa(i)+`"`))
	}
	tooLong := &holdServer{t: t, responses: over}
	if _, err := tooLong.client().ListOpenWorkHolds(ctx); !errors.Is(err, ErrIncompleteHoldList) {
		t.Fatalf("over the page bound = %v", err)
	}
}

func itoa(value int) string { return strconv.Itoa(value) }
