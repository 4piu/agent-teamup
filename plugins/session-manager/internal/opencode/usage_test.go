package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// The bodies are OpenCode 2.2.5's own account reads (F-LIMIT2), redacted.
const (
	usageLimited = `{"location":{"directory":"/work"},"data":{"workspace":{"id":"wrk_1","name":"Default","usageURL":"https://opencode.ai/console/wrk_1/activity/overview"},"go":{"rolling":{"percent":0,"limited":false,"resetsAt":1793954140944},"weekly":{"percent":100,"limited":true,"resetsAt":1794182400000},"monthly":{"percent":65,"limited":false,"resetsAt":1794727721000}},"budgets":[]}}`
	usageNull    = `{"location":{"directory":"/work"},"data":null}`
)

func usageController(t *testing.T, status int, body string) *Controller {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if user, password, ok := request.BasicAuth(); !ok || user != "opencode" || password != "secret" || request.Method != http.MethodGet || request.URL.Path != "/api/experimental/usage/limits" || request.URL.Query().Get("location[directory]") != "/work" {
			http.Error(writer, "wrong request", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		_, _ = writer.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	base, _ := url.Parse(server.URL)
	return &Controller{workspace: "/work", baseURL: base, password: "secret", client: server.Client()}
}

func TestReadUsageReportsTheGoMeters(t *testing.T) {
	usage, err := usageController(t, 200, usageLimited).ReadUsage(context.Background())
	if err != nil || len(usage.Go) != 3 {
		t.Fatal(usage, err)
	}
	weekly := usage.Go["weekly"]
	if weekly.Percent == nil || *weekly.Percent != 100 || !weekly.Limited || !weekly.ResetsAt.Equal(time.UnixMilli(1794182400000)) || usage.Go["rolling"].Limited {
		t.Fatalf("%+v", usage)
	}
}

func TestReadUsageNullAndFailure(t *testing.T) {
	usage, err := usageController(t, 200, usageNull).ReadUsage(context.Background())
	if err != nil || usage.Go != nil {
		t.Fatal(usage, err)
	}
	if _, err = usageController(t, 500, `{}`).ReadUsage(context.Background()); err == nil {
		t.Fatal("a refused read must fail")
	}
	if _, err = usageController(t, 200, `[]`).ReadUsage(context.Background()); err == nil {
		t.Fatal("an invalid read must fail")
	}
}

func TestReadUsageMalformedMeterDoesNotBecomeZero(t *testing.T) {
	const answer = `{"data":{"go":{"rolling":{"percent":"bad","limited":false,"resetsAt":1793954140944},"weekly":{"limited":false,"resetsAt":1794182400000},"monthly":{"percent":0,"limited":false,"resetsAt":1794727721000}}}}`
	usage, err := usageController(t, 200, answer).ReadUsage(context.Background())
	if err != nil || usage.Go["rolling"].Percent != nil || usage.Go["weekly"].Percent != nil ||
		usage.Go["monthly"].Percent == nil || *usage.Go["monthly"].Percent != 0 {
		t.Fatal(usage, err)
	}
	if _, err := usageController(t, 200, `{}`).ReadUsage(context.Background()); err == nil {
		t.Fatal("a missing envelope must not clear a previous reading")
	}
}
