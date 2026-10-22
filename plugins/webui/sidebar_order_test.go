package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func orderRequest(t *testing.T, running runningLauncher, cookie *http.Cookie, csrf, method, body string) (int, map[string]any) {
	t.Helper()
	request := browserRequest(t, method, running.baseURL+"/sidebar-order", cookie, strings.NewReader(body))
	if method != http.MethodGet {
		request.Header.Set("Origin", running.origin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Teamup-CSRF", csrf)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var document map[string]any
	_ = json.NewDecoder(response.Body).Decode(&document)
	return response.StatusCode, document
}

func orderPath(running runningLauncher) string {
	return filepath.Join(*running.instance.bootstrap.ConfigPath, sidebarOrderFile)
}

func orderErrorCode(document map[string]any) string {
	if body, ok := document["error"].(map[string]any); ok {
		code, _ := body["code"].(string)
		return code
	}
	return ""
}

func TestSidebarOrderDefaultsAndAdvancesRevision(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)

	status, document := orderRequest(t, running, cookie, csrf, http.MethodGet, "")
	if status != http.StatusOK || document["revision"] != float64(0) || len(document["channels"].([]any)) != 0 || len(document["members"].([]any)) != 0 {
		t.Fatalf("default = %d %#v", status, document)
	}
	if _, err := os.Stat(orderPath(running)); !os.IsNotExist(err) {
		t.Fatalf("a read created the file: %v", err)
	}
	status, document = orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":["chn_b","chn_a"],"members":["mem_x"]}`)
	if status != http.StatusOK || document["revision"] != float64(1) || document["channels"].([]any)[0] != "chn_b" {
		t.Fatalf("first save = %d %#v", status, document)
	}
	status, document = orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":1,"channels":[],"members":["mem_y","mem_x"]}`)
	if status != http.StatusOK || document["revision"] != float64(2) || len(document["channels"].([]any)) != 0 {
		t.Fatalf("second save = %d %#v", status, document)
	}
	status, document = orderRequest(t, running, cookie, csrf, http.MethodGet, "")
	if status != http.StatusOK || document["revision"] != float64(2) || document["members"].([]any)[0] != "mem_y" {
		t.Fatalf("read back = %d %#v", status, document)
	}
	if data, err := os.ReadFile(orderPath(running)); err != nil || !strings.Contains(string(data), `"mem_y"`) {
		t.Fatalf("file = %q, %v", data, err)
	}
}

func TestSidebarOrderStaleRevisionGetsTheCurrentDocument(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":["chn_a"],"members":[]}`)
	status, document := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":["chn_other"],"members":[]}`)
	current, _ := document["current"].(map[string]any)
	if status != http.StatusConflict || orderErrorCode(document) != "revision_conflict" || current["revision"] != float64(1) || current["channels"].([]any)[0] != "chn_a" {
		t.Fatalf("stale = %d %#v", status, document)
	}
	if data, _ := os.ReadFile(orderPath(running)); strings.Contains(string(data), "chn_other") {
		t.Fatalf("stale save was written: %q", data)
	}
}

func TestSidebarOrderValidation(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	if status, _ := orderRequest(t, running, nil, csrf, http.MethodGet, ""); status != http.StatusUnauthorized {
		t.Fatalf("no session read = %d", status)
	}
	if status, _ := orderRequest(t, running, cookie, "wrong", http.MethodPut, `{"expected_revision":0,"channels":[],"members":[]}`); status != http.StatusForbidden {
		t.Fatalf("bad CSRF = %d", status)
	}
	for _, body := range []string{
		`{"channels":[],"members":[]}`,
		`{"expected_revision":-1,"channels":[],"members":[]}`,
		`{"expected_revision":0,"members":[]}`,
		`{"expected_revision":0,"channels":null,"members":[]}`,
		`{"expected_revision":0,"channels":["chn_a","chn_a"],"members":[]}`,
		`{"expected_revision":0,"channels":[],"members":["mem_a","mem_b","mem_a"]}`,
		`{"expected_revision":0,"channels":["../x"],"members":[]}`,
		`{"expected_revision":0,"channels":["has space"],"members":[]}`,
		`{"expected_revision":0,"channels":[""],"members":[]}`,
		`{"expected_revision":0,"channels":[7],"members":[]}`,
		`{"expected_revision":0,"channels":[],"members":[],"extra":1}`,
		`{not json`,
	} {
		if status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, body); status != http.StatusBadRequest {
			t.Fatalf("%s = %d", body, status)
		}
	}
	// An ID that names nothing today is well formed and accepted.
	if status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":["chn_never_existed"],"members":["mem_gone"]}`); status != http.StatusOK {
		t.Fatalf("unknown well-formed IDs = %d", status)
	}
	// The same ID may appear once in each list.
	if status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":1,"channels":["same_id"],"members":["same_id"]}`); status != http.StatusOK {
		t.Fatalf("one ID in each list = %d", status)
	}
}

func TestSidebarOrderCorruptFileIsReportedNotOverwritten(t *testing.T) {
	for name, content := range map[string]string{
		"not json":          "{not json",
		"duplicate":         `{"revision":1,"channels":["chn_a","chn_a"],"members":[]}`,
		"unknown field":     `{"revision":1,"channels":[],"members":[],"extra":true}`,
		"negative revision": `{"revision":-1,"channels":[],"members":[]}`,
		"oversized":         `{"revision":1,"channels":["` + strings.Repeat("a", maximumSidebarOrderBytes) + `"],"members":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newCoreFixture(t)
			running := startTestLauncher(t, fixture, Options{})
			cookie, csrf := signInBrowser(t, running)
			if err := os.MkdirAll(*running.instance.bootstrap.ConfigPath, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(orderPath(running), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if status, document := orderRequest(t, running, cookie, csrf, http.MethodGet, ""); status != http.StatusInternalServerError || orderErrorCode(document) != "sidebar_order_unreadable" ||
				!strings.Contains(document["error"].(map[string]any)["message"].(string), "fix or remove it") {
				t.Fatalf("read = %d %#v", status, document)
			}
			if status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":[],"members":[]}`); status != http.StatusInternalServerError {
				t.Fatalf("write = %d", status)
			}
			if data, _ := os.ReadFile(orderPath(running)); string(data) != content {
				t.Fatalf("file overwritten (%d bytes)", len(data))
			}
		})
	}
}

func TestSidebarOrderOversizedSaveIsRefusedAndKeepsTheGoodDocument(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	if status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":0,"channels":["chn_keep"],"members":[]}`); status != http.StatusOK {
		t.Fatalf("setup = %d", status)
	}
	good, _ := os.ReadFile(orderPath(running))
	ids := func(count int) string {
		var list []string
		for index := 0; index < count; index++ {
			list = append(list, fmt.Sprintf(`"m%06d"`, index))
		}
		return strings.Join(list, ",")
	}
	// Far over the bound: refused while the body is read.
	status, document := orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":1,"channels":[],"members":[`+ids(40000)+`]}`)
	if status != http.StatusRequestEntityTooLarge || orderErrorCode(document) != "order_too_large" || !strings.Contains(document["error"].(map[string]any)["message"].(string), "256 KiB") {
		t.Fatalf("huge = %d %#v", status, document)
	}
	requireOrderLimit(t, document)
	// Under the body bound but over it once stored with indentation: also refused.
	status, document = orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":1,"channels":[],"members":[`+ids(30000)+`]}`)
	if status != http.StatusRequestEntityTooLarge || orderErrorCode(document) != "order_too_large" {
		t.Fatalf("stored size = %d %#v", status, document)
	}
	requireOrderLimit(t, document)
	if after, _ := os.ReadFile(orderPath(running)); string(after) != string(good) {
		t.Fatalf("the prior document changed")
	}
	// The prior document is still the current one and still accepts the next save.
	if status, document := orderRequest(t, running, cookie, csrf, http.MethodGet, ""); status != http.StatusOK || document["revision"] != float64(1) {
		t.Fatalf("after refusal = %d %#v", status, document)
	}
	// A document that fits the bound as stored is accepted.
	status, _ = orderRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_revision":1,"channels":[],"members":[`+ids(7000)+`]}`)
	if status != http.StatusOK {
		t.Fatalf("a large document that fits = %d", status)
	}
	if info, err := os.Stat(orderPath(running)); err != nil || info.Size() > maximumSidebarOrderBytes {
		t.Fatalf("stored size %v, %v", info, err)
	}
}

func TestConcurrentOrderSavesFromOneRevisionAdmitOne(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	var wait sync.WaitGroup
	statuses := make(chan int, 8)
	for index := range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			status, _ := orderRequest(t, running, cookie, csrf, http.MethodPut, fmt.Sprintf(`{"expected_revision":0,"channels":["chn_%d"],"members":[]}`, index))
			statuses <- status
		}()
	}
	wait.Wait()
	close(statuses)
	won := 0
	for status := range statuses {
		if status == http.StatusOK {
			won++
		} else if status != http.StatusConflict {
			t.Fatalf("status = %d", status)
		}
	}
	if won != 1 {
		t.Fatalf("%d saves from revision 0 succeeded", won)
	}
}

// The page names the limit in its own words from this number, not from the message (AT-144 A6).
func requireOrderLimit(t *testing.T, document map[string]any) {
	t.Helper()
	details, _ := document["error"].(map[string]any)["details"].(map[string]any)
	if limit, _ := details["limit_bytes"].(float64); limit != maximumSidebarOrderBytes {
		t.Fatalf("details = %#v, want limit_bytes %d", details, maximumSidebarOrderBytes)
	}
}
