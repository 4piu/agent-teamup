package webui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func avatarRequest(t *testing.T, running runningLauncher, cookie *http.Cookie, csrf, method, body string) (int, map[string]any) {
	t.Helper()
	request := browserRequest(t, method, running.baseURL+"/avatars", cookie, strings.NewReader(body))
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

func TestAvatarChoicesPersistInProjectConfig(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := bootstrapBrowser(t, running)

	status, document := avatarRequest(t, running, cookie, csrf, http.MethodGet, "")
	if status != http.StatusOK || document["revision"] != float64(0) {
		t.Fatalf("empty list = %d %#v", status, document)
	}
	status, document = avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":null,"member_id":"mem_a","seed":"k3Xq9"}`)
	if status != http.StatusOK || document["revision"] != float64(1) {
		t.Fatalf("set = %d %#v", status, document)
	}
	// Another member's choice does not conflict with this one.
	status, document = avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":null,"member_id":"mem_b","seed":"bee"}`)
	if status != http.StatusOK || document["revision"] != float64(2) {
		t.Fatalf("other member = %d %#v", status, document)
	}
	// A save from a stale view of this member is refused with the current list.
	status, document = avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":null,"member_id":"mem_a","seed":"other"}`)
	if status != http.StatusConflict || document["current"].(map[string]any)["revision"] != float64(2) {
		t.Fatalf("stale = %d %#v", status, document)
	}
	path := filepath.Join(*running.instance.bootstrap.ConfigPath, avatarsFile)
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), `"k3Xq9"`) {
		t.Fatalf("file = %q, %v", data, err)
	}
	// null returns the member to its default picture.
	status, document = avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":"k3Xq9","member_id":"mem_a","seed":null}`)
	if status != http.StatusOK || len(document["members"].(map[string]any)) != 1 {
		t.Fatalf("reset = %d %#v", status, document)
	}
}

func TestAvatarSavesNeedSessionCSRFAndValidInput(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	if status, _ := avatarRequest(t, running, nil, csrf, http.MethodGet, ""); status != http.StatusUnauthorized {
		t.Fatalf("no session read = %d", status)
	}
	if status, _ := avatarRequest(t, running, cookie, "wrong", http.MethodPut, `{"expected_seed":null,"member_id":"mem_a","seed":"x"}`); status != http.StatusForbidden {
		t.Fatalf("bad CSRF = %d", status)
	}
	for _, body := range []string{
		`{"member_id":"mem_a","seed":"x"}`,
		`{"expected_seed":null,"member_id":"../x","seed":"x"}`,
		`{"expected_seed":null,"member_id":"mem_a","seed":"has space"}`,
		`{"expected_seed":"bad seed","member_id":"mem_a","seed":"x"}`,
		`{"expected_seed":null,"member_id":"mem_a","seed":"x","extra":1}`,
	} {
		if status, _ := avatarRequest(t, running, cookie, csrf, http.MethodPut, body); status != http.StatusBadRequest {
			t.Fatalf("%s = %d", body, status)
		}
	}
}

func TestAvatarCorruptFileIsReportedNotOverwritten(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	directory := *running.instance.bootstrap.ConfigPath
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, avatarsFile)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, document := avatarRequest(t, running, cookie, csrf, http.MethodGet, ""); status != http.StatusInternalServerError ||
		!strings.Contains(document["error"].(map[string]any)["message"].(string), "fix or remove it") {
		t.Fatalf("corrupt read = %d %#v", status, document)
	}
	if status, _ := avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":null,"member_id":"mem_a","seed":"x"}`); status != http.StatusInternalServerError {
		t.Fatalf("corrupt write = %d", status)
	}
	if data, _ := os.ReadFile(path); string(data) != "{not json" {
		t.Fatalf("file overwritten: %q", data)
	}
}

func TestConcurrentSavesFromOnePictureAdmitOne(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	var wait sync.WaitGroup
	statuses := make(chan int, 8)
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			status, _ := avatarRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_seed":null,"member_id":"mem_a","seed":"x"}`)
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
		t.Fatalf("%d saves from the default picture succeeded", won)
	}
}
