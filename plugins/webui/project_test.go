package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func projectRequest(t *testing.T, running runningLauncher, cookie *http.Cookie, csrf, method, body string, changes ...func(*http.Request)) (int, map[string]any) {
	t.Helper()
	request := browserRequest(t, method, running.baseURL+"/project", cookie, strings.NewReader(body))
	if method != http.MethodGet {
		request.Header.Set("Origin", running.origin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Teamup-CSRF", csrf)
	}
	for _, change := range changes {
		change(request)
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

func TestProjectAliasPersistsAndClearsWithExactComparison(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	path := running.instance.projectPath()
	status, document := projectRequest(t, running, cookie, csrf, http.MethodGet, "")
	if status != http.StatusOK || !reflect.DeepEqual(document, map[string]any{"revision": float64(0), "alias": nil}) {
		t.Fatalf("absent project = %d %#v", status, document)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a read created project config: %v", err)
	}
	status, document = projectRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_alias":null,"alias":"  太空 🚀  "}`)
	if status != http.StatusOK || document["alias"] != "太空 🚀" || document["revision"] != float64(1) {
		t.Fatalf("set = %d %#v", status, document)
	}
	stored, err := readProject(path)
	if err != nil || stored.Alias == nil || *stored.Alias != "太空 🚀" || stored.Revision != 1 {
		t.Fatalf("disk = %#v %v", stored, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"expected_alias":null,"alias":"Other"}`, `{"expected_alias":" 太空 🚀 ","alias":"Other"}`} {
		status, conflict := projectRequest(t, running, cookie, csrf, http.MethodPut, body)
		if status != http.StatusConflict || !reflect.DeepEqual(conflict["current"], document) ||
			!reflect.DeepEqual(conflict["error"], map[string]any{"code": "revision_conflict", "message": "The project name was changed elsewhere. Review it and save again."}) {
			t.Fatalf("conflict = %d %#v", status, conflict)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatal("a conflict changed the file")
		}
	}
	status, document = projectRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_alias":"太空 🚀","alias":"Next"}`)
	if status != http.StatusOK || document["alias"] != "Next" || document["revision"] != float64(2) {
		t.Fatalf("replace = %d %#v", status, document)
	}
	status, document = projectRequest(t, running, cookie, csrf, http.MethodPut, `{"expected_alias":"Next","alias":null}`)
	if status != http.StatusOK || document["alias"] != nil || document["revision"] != float64(3) {
		t.Fatalf("clear = %d %#v", status, document)
	}
	status, document = projectRequest(t, running, cookie, csrf, http.MethodGet, "")
	if status != http.StatusOK || document["alias"] != nil || document["revision"] != float64(3) {
		t.Fatalf("read clear = %d %#v", status, document)
	}
}

func TestProjectAliasValidation(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	for _, body := range []string{
		`{}`, `null`, `[]`, `{"alias":"Name"}`, `{"expected_alias":null}`,
		`{"expected_alias":7,"alias":"Name"}`, `{"expected_alias":null,"alias":7}`,
		`{"expected_alias":null,"alias":""}`, `{"expected_alias":null,"alias":"   "}`,
		`{"expected_alias":null,"alias":"has\nnewline"}`, `{"expected_alias":null,"alias":"has\u0000null"}`,
		`{"expected_alias":null,"alias":"has\u007fcontrol"}`, `{"expected_alias":null,"alias":"has\u0085control"}`,
		`{"expected_alias":null,"alias":"Name","extra":1}`, `{"expected_alias":null,"alias":"Name"} {}`,
		fmt.Sprintf(`{"expected_alias":null,"alias":%q}`, strings.Repeat("a", 129)),
		fmt.Sprintf(`{"expected_alias":null,"alias":%q}`, strings.Repeat("🚀", 129)),
	} {
		if status, document := projectRequest(t, running, cookie, csrf, http.MethodPut, body); status != http.StatusBadRequest {
			t.Fatalf("invalid %q = %d %#v", body, status, document)
		}
	}
	if _, err := os.Stat(running.instance.projectPath()); !os.IsNotExist(err) {
		t.Fatalf("validation failure created a file: %v", err)
	}
	// Unicode names get the same character allowance as ASCII names.
	for _, alias := range []string{strings.Repeat("a", 128), strings.Repeat("界", 128), strings.Repeat("🚀", 128)} {
		status, document := projectRequest(t, running, cookie, csrf, http.MethodPut, fmt.Sprintf(`{"expected_alias":null,"alias":%q}`, " \t"+alias+"\n "))
		if status != http.StatusOK || document["alias"] != alias {
			t.Fatalf("valid Unicode name = %d %#v", status, document)
		}
		if status, _ := projectRequest(t, running, cookie, csrf, http.MethodPut, fmt.Sprintf(`{"expected_alias":%q,"alias":null}`, alias)); status != http.StatusOK {
			t.Fatalf("clear = %d", status)
		}
	}
}

func TestProjectAliasUsesBrowserSessionAndMutationRules(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	body := `{"expected_alias":null,"alias":"Name"}`
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if status, _ := projectRequest(t, running, nil, csrf, method, body); status != http.StatusUnauthorized {
			t.Fatalf("no browser session %s = %d", method, status)
		}
	}
	for _, test := range []struct {
		name   string
		status int
		change func(*http.Request)
	}{
		{"CSRF", http.StatusForbidden, func(request *http.Request) { request.Header.Set("X-Teamup-CSRF", "wrong") }},
		{"missing CSRF", http.StatusForbidden, func(request *http.Request) { request.Header.Del("X-Teamup-CSRF") }},
		{"foreign origin", http.StatusForbidden, func(request *http.Request) { request.Header.Set("Origin", "http://elsewhere.invalid") }},
		{"missing origin", http.StatusForbidden, func(request *http.Request) { request.Header.Del("Origin") }},
		{"content type", http.StatusUnsupportedMediaType, func(request *http.Request) { request.Header.Set("Content-Type", "text/plain") }},
		{"query", http.StatusNotFound, func(request *http.Request) { request.URL.RawQuery = "unexpected=1" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if status, _ := projectRequest(t, running, cookie, csrf, http.MethodPut, body, test.change); status != test.status {
				t.Fatalf("status = %d, want %d", status, test.status)
			}
		})
	}
	if status, _ := projectRequest(t, running, cookie, csrf, http.MethodPost, body); status != http.StatusNotFound {
		t.Fatalf("unsupported method = %d", status)
	}
	if _, err := os.Stat(running.instance.projectPath()); !os.IsNotExist(err) {
		t.Fatalf("refusal created config: %v", err)
	}
}

func TestProjectAliasCorruptFilesAreReportedAndKept(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	cookie, csrf := bootstrapBrowser(t, running)
	path := running.instance.projectPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{not json`, `null`, `[]`, `{"revision":-1,"alias":null}`, `{"revision":1,"alias":7}`,
		`{"revision":1,"alias":""}`, `{"revision":1,"alias":" Name "}`, `{"revision":1,"alias":"bad\nname"}`,
		`{"revision":1,"alias":null,"unsupported":true}`, `{"revision":1,"alias":null} {}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			status, document := projectRequest(t, running, cookie, csrf, method, `{"expected_alias":null,"alias":"New"}`)
			if status != http.StatusInternalServerError || !strings.Contains(document["error"].(map[string]any)["message"].(string), "fix or remove it") {
				t.Fatalf("%s corrupt %q = %d %#v", method, data, status, document)
			}
			if _, exists := document["current"]; exists {
				t.Fatalf("unreadable config exposed a current document: %#v", document)
			}
		}
		if after, _ := os.ReadFile(path); string(after) != data {
			t.Fatalf("corrupt config overwritten: %q", after)
		}
	}
}

func TestConcurrentProjectAliasSavesAcrossLaunchersAdmitOne(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	// Separate in-process mutexes sharing only the config directory exercise
	// the filesystem lock, not merely one launcher's mutex.
	instances := []*launcher{running.instance, {bootstrap: running.instance.bootstrap}}
	statuses := make(chan int, 12)
	errors := make(chan error, 12)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for index := range 12 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			alias := fmt.Sprintf("Project %d", index)
			_, status, err := instances[index%2].updateProject(nil, &alias)
			statuses <- status
			errors <- err
		}()
	}
	close(start)
	wait.Wait()
	close(statuses)
	close(errors)
	won := 0
	for status := range statuses {
		if status == http.StatusOK {
			won++
		} else if status != http.StatusConflict {
			t.Fatalf("save status = %d", status)
		}
	}
	if won != 1 {
		for err := range errors {
			t.Log(err)
		}
		t.Fatalf("%d concurrent saves won", won)
	}
	document, err := readProject(running.instance.projectPath())
	if err != nil || document.Revision != 1 || document.Alias == nil {
		t.Fatalf("stored winner = %#v %v", document, err)
	}
	if files, err := filepath.Glob(filepath.Join(filepath.Dir(running.instance.projectPath()), ".project.json-*")); err != nil || len(files) != 0 {
		t.Fatalf("temporary files left = %v %v", files, err)
	}
}

func TestProjectAliasAndPicturesKeepIndependentDocuments(t *testing.T) {
	running := startTestLauncher(t, newCoreFixture(t), Options{})
	other := &launcher{bootstrap: running.instance.bootstrap}
	results := make(chan error, 2)
	go func() {
		alias := "Shared project"
		_, status, err := running.instance.updateProject(nil, &alias)
		if status != http.StatusOK && err == nil {
			err = fmt.Errorf("alias status = %d", status)
		}
		results <- err
	}()
	go func() {
		seed := "picture"
		_, status, err := other.updateAvatars("mem_a", nil, &seed)
		if status != http.StatusOK && err == nil {
			err = fmt.Errorf("picture status = %d", status)
		}
		results <- err
	}()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	project, err := readProject(running.instance.projectPath())
	if err != nil || project.Revision != 1 || project.Alias == nil || *project.Alias != "Shared project" {
		t.Fatalf("project = %#v %v", project, err)
	}
	pictures, err := readAvatars(running.instance.avatarsPath())
	if err != nil || pictures.Revision != 1 || pictures.Members["mem_a"].Seed != "picture" {
		t.Fatalf("pictures = %#v %v", pictures, err)
	}
}

func TestSharedConfigRejectsNonObjectPictureFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), avatarsFile)
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAvatars(path); err == nil {
		t.Fatal("a non-object config was silently treated as defaults")
	}
	if data, _ := os.ReadFile(path); string(data) != "null" {
		t.Fatalf("config was changed: %q", data)
	}
}
