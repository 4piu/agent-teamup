//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A tester-owned fixture service (fixture-service/) holds a real service
// session, declares one published resource type and posts a batch of changes
// when the test drops a command file. It records the exact status, Retry-After
// header and body. No model, native app or real session manager is involved.

type changeService struct {
	f   *fixture
	dir string
	id  string
}

func (f *fixture) configExists(rel string) bool {
	_, err := os.Stat(filepath.Join(f.teamup(), "config", filepath.FromSlash(rel)))
	return err == nil
}

// installChangeService builds the fixture bundle, installs it through the
// entry's public install and enables it. Call after f.up().
func (f *fixture) installChangeService() *changeService {
	return f.installChangeServiceWith("manifest.json")
}

// installChangeServiceWith installs the fixture with the named manifest from
// fixture-service/ (manifest-bridge.json has no published resources, so it also
// installs on builds that predate the published-resource handshake).
func (f *fixture) installChangeServiceWith(manifestFile string) *changeService {
	f.t.Helper()
	const pluginID = "fu.changes"
	cs := &changeService{f: f, dir: filepath.Join(f.root, "service-"+pluginID)}
	bundle := filepath.Join(cs.dir, "bundle")
	state := filepath.Join(cs.dir, "state")
	for _, d := range []string{filepath.Join(bundle, "config-defaults"), state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.t.Fatal(err)
		}
	}
	f.goBuildTagged(".", filepath.Join(bundle, "teamup-fu-fixture-service"), "./acceptance/followup/fixture-service", "acceptance")
	manifest, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance", "followup", "fixture-service", manifestFile))
	if err != nil {
		f.t.Fatal(err)
	}
	{
		var doc map[string]any
		if err := json.Unmarshal(manifest, &doc); err != nil {
			f.t.Fatal(err)
		}
		doc["entrypoint"].(map[string]any)["arguments"] = []string{state}
		if manifest, err = json.Marshal(doc); err != nil {
			f.t.Fatal(err)
		}
	}
	if strings.HasPrefix(manifestFile, "manifest-schema") {
		schemaFile := "schema.json"
		if manifestFile == "manifest-schema-own.json" {
			schemaFile = "schema-own.json"
		}
		schema, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance", "followup", "fixture-service", schemaFile))
		if err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, "schema.json"), schema, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	defaults, _ := json.Marshal(map[string]any{"state_dir": state})
	for name, data := range map[string][]byte{"manifest.json": manifest, "THIRD_PARTY_NOTICES.txt": []byte("Test fixture has no third-party dependencies.\n"), "config-defaults/settings.json": defaults} {
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	manager := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(manager); err != nil {
		f.goBuild(".", manager, "./cmd/teamup")
	}
	install := exec.Command(manager, "install", bundle)
	install.Dir, install.Env = f.project, f.env
	if out, err := install.CombinedOutput(); err != nil {
		f.t.Fatalf("fixture precondition: install service bundle: %v\n%s", err, out)
	}
	cs.id = pluginID
	f.must("plugin", "enable", pluginID, "--json")
	cs.dir = state
	f.waitFor(actionTimeout, func() bool { _, err := os.Stat(filepath.Join(state, "ready")); return err == nil }, "the fixture service's ready marker")
	return cs
}

type changeResult struct {
	Status      int             `json:"status"`
	RetryHeader string          `json:"retry_after_header"`
	Body        json.RawMessage `json:"body"`
	Err         string          `json:"error"`
}

func (r changeResult) errorField(name string) string {
	var e struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	switch name {
	case "code":
		return e.Error.Code
	case "message":
		return e.Error.Message
	}
	return ""
}

func (r changeResult) details() map[string]any {
	var e struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Details
}

var changeNames int

// send posts one batch of count changes with distinct resource ids from start.
func (cs *changeService) send(count, start int) changeResult {
	cs.f.t.Helper()
	changeNames++
	name := fmt.Sprintf("b%03d", changeNames)
	data, _ := json.Marshal(map[string]any{"name": name, "count": count, "start": start})
	tmp := filepath.Join(cs.dir, "cmd", name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		cs.f.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(cs.dir, "cmd", name+".json")); err != nil {
		cs.f.t.Fatal(err)
	}
	out := filepath.Join(cs.dir, "out", name+".json")
	var raw []byte
	cs.f.waitFor(actionTimeout, func() bool {
		var err error
		raw, err = os.ReadFile(out)
		return err == nil
	}, "the fixture service's answer to batch "+name)
	var r changeResult
	if err := json.Unmarshal(raw, &r); err != nil {
		cs.f.t.Fatalf("batch %s result: %v\n%s", name, err, raw)
	}
	if r.Err != "" {
		cs.f.t.Fatalf("batch %s: the fixture's own request failed: %s", name, r.Err)
	}
	return r
}

// setSettings changes visible settings through the operator route.
func (f *fixture) setSettings(handle string, values map[string]any) {
	f.t.Helper()
	var doc struct {
		Revision string `json:"revision"`
	}
	// The install writes the plugin's section file; the room must absorb that
	// edit before an operator can change settings.
	if out, errOut, code := f.run("config", "reload"); code != 0 {
		f.t.Fatalf("fixture precondition: config reload: exit %d\n%s%s", code, out, errOut)
	}
	f.do(http.MethodGet, "/v1/config", handle, nil).decode(f.t, &doc)
	r := f.do(http.MethodPut, "/v1/config/settings", handle, map[string]any{"expected_revision": doc.Revision, "values": values})
	if r.Status != http.StatusOK {
		f.t.Fatalf("set %v: %d %s", values, r.Status, r.Body)
	}
}

func noRetryAdvice(t *testing.T, r changeResult) {
	t.Helper()
	if r.RetryHeader != "" {
		t.Fatalf("Retry-After header %q on a refusal that must not suggest a retry: %s", r.RetryHeader, r.Body)
	}
	if _, ok := r.details()["retry_after"]; ok || strings.Contains(string(r.Body), "retry_after") {
		t.Fatalf("retry_after present on a refusal that must not suggest a retry: %s", r.Body)
	}
}

// FUC-11a: the rate refusal names its settings (A7 item 2).
func TestFUC11aRateRefusalNamesItsSettings(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	cs := f.installChangeService()
	f.setSettings(op, map[string]any{"service_change_rate_per_s": 1, "service_change_burst": 4})
	if r := cs.send(4, 0); r.Status != http.StatusOK {
		t.Fatalf("fixture precondition: a batch equal to the burst must pass on a full bucket: %d %s", r.Status, r.Body)
	}
	r := cs.send(4, 100)
	if r.Status != http.StatusTooManyRequests || r.errorField("code") != "rate_limited" {
		t.Fatalf("want 429 rate_limited, got %d %s", r.Status, r.Body)
	}
	want := "service change rate exceeded (service_change_rate_per_s=1, service_change_burst=4)"
	if got := r.errorField("message"); got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
	if n, err := strconv.Atoi(r.RetryHeader); err != nil || n < 1 {
		t.Fatalf("Retry-After header %q must be a positive integer", r.RetryHeader)
	}
	if v, ok := r.details()["retry_after"]; !ok || fmt.Sprint(v) == "0" {
		t.Fatalf("body must carry a positive retry_after: %s", r.Body)
	}
}

// FUC-11b/11c: a batch above the burst can never pass and says so at once.
func TestFUC11bcOversizedBatchIsRefusedAtOnce(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	cs := f.installChangeService()
	f.setSettings(op, map[string]any{"service_change_rate_per_s": 10000, "service_change_burst": 4})
	r := cs.send(5, 0)
	if r.Status != http.StatusRequestEntityTooLarge || r.errorField("code") != "batch_too_large" {
		t.Fatalf("burst 4, batch 5: want 413 batch_too_large, got %d %s", r.Status, r.Body)
	}
	if got, want := r.errorField("message"), "service change batch of 5 exceeds service_change_burst (4)"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
	noRetryAdvice(t, r)
	// Nothing from the refused batch was applied: the same ids are accepted later as new.
	if r := cs.send(4, 0); r.Status != http.StatusOK {
		t.Fatalf("a batch equal to the burst (4) must be admitted on a full bucket: %d %s", r.Status, r.Body)
	}
	// FUC-11d: raising the burst by the visible setting lets the former 413 batch pass.
	f.setSettings(op, map[string]any{"service_change_burst": 10})
	time.Sleep(200 * time.Millisecond)
	if r := cs.send(5, 100); r.Status != http.StatusOK {
		t.Fatalf("after raising the burst to 10, a batch of 5 must pass: %d %s", r.Status, r.Body)
	}
	// And a rate refusal now names the new numbers.
	f.setSettings(op, map[string]any{"service_change_rate_per_s": 1, "service_change_burst": 6})
	time.Sleep(200 * time.Millisecond)
	_ = cs.send(6, 200)
	r = cs.send(6, 300)
	if want := "service change rate exceeded (service_change_rate_per_s=1, service_change_burst=6)"; r.Status != http.StatusTooManyRequests || r.errorField("message") != want {
		t.Fatalf("want 429 %q, got %d %s", want, r.Status, r.Body)
	}
}

// FUC-11b at the default burst (A13 D6): no fixed 100-change cap remains.
func TestFUC11DefaultBurstHasNoHiddenCap(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	cs := f.installChangeService()
	// The default burst (500) is kept; only the refill rate is raised so that
	// consecutive full-size batches do not depend on wall-clock refill.
	f.setSettings(op, map[string]any{"service_change_rate_per_s": 10000})
	start := 0
	for _, n := range []int{100, 101, 500} {
		time.Sleep(150 * time.Millisecond)
		if r := cs.send(n, start); r.Status != http.StatusOK {
			t.Fatalf("a batch of %d at the default burst must be admitted: %d %s", n, r.Status, r.Body)
		}
		start += 1000
	}
	time.Sleep(150 * time.Millisecond)
	r := cs.send(501, start)
	if r.Status != http.StatusRequestEntityTooLarge || r.errorField("code") != "batch_too_large" {
		t.Fatalf("a batch of 501 at the default burst 500: want 413 batch_too_large (not the former 400), got %d %s", r.Status, r.Body)
	}
	if got, want := r.errorField("message"), "service change batch of 501 exceeds service_change_burst (500)"; got != want {
		t.Fatalf("message %q, want %q", got, want)
	}
	noRetryAdvice(t, r)
}
