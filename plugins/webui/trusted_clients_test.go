package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testClock is a settable clock for expiry and window tests.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
}

func (clock *testClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *testClock) Advance(duration time.Duration) {
	clock.mu.Lock()
	clock.now = clock.now.Add(duration)
	clock.mu.Unlock()
}

// settingsRequest calls an authenticated launcher route with the cookie and
// CSRF token, decoding the JSON answer.
func settingsRequest(t *testing.T, running runningLauncher, cookie *http.Cookie, csrf, method, route, body string) (int, map[string]any) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := browserRequest(t, method, running.baseURL+route, cookie, reader)
	request.Header.Set("Origin", running.origin)
	if csrf != "" {
		request.Header.Set("X-Teamup-CSRF", csrf)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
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

func errorCode(document map[string]any) string {
	failure, _ := document["error"].(map[string]any)
	code, _ := failure["code"].(string)
	return code
}

// lockedTrust evaluates check on the launcher's auth state under its mutex.
func lockedTrust(running runningLauncher, check func(*launcher) bool) bool {
	running.instance.authMu.Lock()
	defer running.instance.authMu.Unlock()
	return check(running.instance)
}

func readTrustFile(t *testing.T, running runningLauncher) []byte {
	t.Helper()
	data, err := os.ReadFile(running.instance.trustPath())
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A paired browser returns after a restart at the same address with its
// cookie alone: the namespace and verifier persist, activation is new.
func TestPairRestartReturn(t *testing.T) {
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	first := startTestLauncherFor(t, bootstrap, Options{})
	cookie, _ := signInBrowser(t, first)
	path := first.instance.authenticatedPath
	if err := first.instance.shutdown(); err != nil {
		t.Fatal(err)
	}

	second := startTestLauncherFor(t, bootstrap, Options{})
	if second.instance.authenticatedPath != path {
		t.Fatalf("namespace changed across restart: %q -> %q", path, second.instance.authenticatedPath)
	}
	if status, document := settingsRequest(t, second, cookie, "", http.MethodGet, "/trusted-clients", ""); status != http.StatusUnauthorized || errorCode(document) != "activation_required" {
		t.Fatalf("unactivated read after restart = %d %v", status, document)
	}
	csrf := activateTestBrowser(t, second, cookie)
	status, document := settingsRequest(t, second, cookie, csrf, http.MethodGet, "/trusted-clients", "")
	if status != http.StatusOK || len(document["clients"].([]any)) != 1 {
		t.Fatalf("trusted clients after return = %d %v", status, document)
	}
}

// Settings lists public rows only; the store holds a digest, never the
// credential, and neither appears in any answer.
func TestTrustedClientsHideCredentials(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, _ := signInBrowser(t, running)
	_, credential, _ := strings.Cut(cookie.Value, ".")
	digest := credentialDigest(credential)
	stored := readTrustFile(t, running)
	if bytes.Contains(stored, []byte(credential)) || !bytes.Contains(stored, []byte(digest)) {
		t.Fatalf("store = %s", stored)
	}
	info, err := os.Stat(running.instance.trustPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %v, %v", info, err)
	}
	request := browserRequest(t, http.MethodGet, running.baseURL+"/trusted-clients", cookie, nil)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || bytes.Contains(data, []byte(credential)) || bytes.Contains(data, []byte(digest)) ||
		bytes.Contains(data, []byte("credential")) || !bytes.Contains(data, []byte(`"state":"active"`)) || !bytes.Contains(data, []byte(`"default_expire_after_days":null`)) ||
		!bytes.Contains(data, []byte(`"expire_after_days":null`)) || !bytes.Contains(data, []byte(`"expires_at":null`)) || bytes.Contains(data, []byte("inactivity_days")) {
		t.Fatalf("view = %s %s", response.Status, data)
	}
}

func TestRenameRevokeAndSelfRevoke(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	laptop, laptopCSRF := signInBrowser(t, running)
	phone, phoneCSRF := signInBrowser(t, running)
	laptopID, _, _ := strings.Cut(laptop.Value, ".")
	phoneID, _, _ := strings.Cut(phone.Value, ".")

	_, view := settingsRequest(t, running, laptop, laptopCSRF, http.MethodGet, "/trusted-clients", "")
	revision := int64(view["revision"].(float64))
	if view["current_client_id"] != laptopID || revision != 2 {
		t.Fatalf("view = %v", view)
	}

	// A stale or missing revision changes nothing.
	if status, document := settingsRequest(t, running, laptop, laptopCSRF, http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":1,"name":"Phone"}`); status != http.StatusConflict ||
		errorCode(document) != "revision_conflict" || document["current"] == nil {
		t.Fatalf("stale rename = %d %v", status, document)
	}
	if status, _ := settingsRequest(t, running, laptop, laptopCSRF, http.MethodPost, "/trusted-clients/"+phoneID+":revoke", `{}`); status != http.StatusBadRequest {
		t.Fatalf("revoke without revision = %d", status)
	}
	if status, _ := settingsRequest(t, running, laptop, "", http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":2,"name":"Phone"}`); status != http.StatusForbidden {
		t.Fatalf("rename without CSRF = %d", status)
	}
	if status, _ := settingsRequest(t, running, laptop, phoneCSRF, http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":2,"name":"Phone"}`); status != http.StatusForbidden {
		t.Fatalf("rename with another client's CSRF = %d", status)
	}
	if status, _ := settingsRequest(t, running, laptop, laptopCSRF, http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":2,"name":"Phone","extra":1}`); status != http.StatusBadRequest {
		t.Fatalf("rename with unknown field = %d", status)
	}
	if status, _ := settingsRequest(t, running, laptop, laptopCSRF, http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":2,"name":"  "}`); status != http.StatusBadRequest {
		t.Fatalf("blank rename = %d", status)
	}

	status, document := settingsRequest(t, running, laptop, laptopCSRF, http.MethodPut, "/trusted-clients/"+phoneID, `{"expected_revision":2,"name":"  Phone "}`)
	client, _ := document["client"].(map[string]any)
	if status != http.StatusOK || client["name"] != "Phone" || document["revision"] != float64(3) {
		t.Fatalf("rename = %d %v", status, document)
	}

	// The phone's open presence stream ends at revocation; the laptop stays usable.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	presence := browserRequest(t, http.MethodGet, running.baseURL+"/browser-presence?tab=0123456789abcdef0123456789abcdef", phone, nil).WithContext(ctx)
	presenceResponse, err := http.DefaultClient.Do(presence)
	if err != nil {
		t.Fatal(err)
	}
	defer presenceResponse.Body.Close()
	presenceReader := bufio.NewReader(presenceResponse.Body)
	if line, err := presenceReader.ReadString('\n'); err != nil || line != "event: browser.presence\n" {
		t.Fatalf("presence = %q %v", line, err)
	}
	events := browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/events?after_sequence=0&tab=0123456789abcdef0123456789abcdef", phone, nil).WithContext(ctx)
	eventsResponse, err := http.DefaultClient.Do(events)
	if err != nil {
		t.Fatal(err)
	}
	defer eventsResponse.Body.Close()
	eventsReader := bufio.NewReader(eventsResponse.Body)
	if line, err := eventsReader.ReadString('\n'); err != nil || line != "event: live.snapshot\n" {
		t.Fatalf("events = %q %v", line, err)
	}

	status, document = settingsRequest(t, running, laptop, laptopCSRF, http.MethodPost, "/trusted-clients/"+phoneID+":revoke", `{"expected_revision":3}`)
	if status != http.StatusOK || document["state"] != "revoked" || document["client_id"] != phoneID || document["revision"] != float64(4) {
		t.Fatalf("revoke = %d %v", status, document)
	}
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, presenceReader)
		_, _ = io.Copy(io.Discard, eventsReader)
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("revoked client's streams stayed open")
	}
	if status, document := settingsRequest(t, running, phone, phoneCSRF, http.MethodGet, "/trusted-clients", ""); status != http.StatusUnauthorized || errorCode(document) != "unauthenticated" {
		t.Fatalf("revoked read = %d %v", status, document)
	}
	if response := activationRequest(t, running, phone); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked activation = %s", response.Status)
	} else {
		_ = response.Body.Close()
	}
	if status, _ := settingsRequest(t, running, laptop, laptopCSRF, http.MethodGet, "/api/v1/snapshot", ""); status != http.StatusOK {
		t.Fatalf("other client after revoke = %d", status)
	}
	if bytes.Contains(readTrustFile(t, running), []byte(phoneID)) {
		t.Fatal("revoked row remains in the store")
	}

	// Self-revocation answers, clears the cookie and denies the bearer.
	request := browserRequest(t, http.MethodPost, running.baseURL+"/trusted-clients/"+laptopID+":revoke", laptop, strings.NewReader(`{"expected_revision":4}`))
	request.Header.Set("Origin", running.origin)
	request.Header.Set("X-Teamup-CSRF", laptopCSRF)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	cleared := response.Cookies()
	if response.StatusCode != http.StatusOK || len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Path != running.instance.authenticatedPath {
		t.Fatalf("self-revoke = %s, cookies %#v", response.Status, cleared)
	}
	if status, _ := settingsRequest(t, running, laptop, laptopCSRF, http.MethodGet, "/trusted-clients", ""); status != http.StatusUnauthorized {
		t.Fatalf("self-revoked read = %d", status)
	}
}

// Expiry is checked only at activation, against the previous committed
// activation; background traffic does not renew it and there is no sweep.
// Each browser uses its own expiry; the default only seeds new browsers.
func TestPerClientExpiryAtActivation(t *testing.T) {
	fixture := newCoreFixture(t)
	clock := newTestClock()
	running := startTestLauncher(t, fixture, Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)
	firstID, _, _ := strings.Cut(cookie.Value, ".")

	// Never: a return after years still works.
	clock.Advance(5 * 365 * 24 * time.Hour)
	csrf = activateTestBrowser(t, running, cookie)
	for _, body := range []string{`{"expected_revision":1,"default_expire_after_days":0}`, `{"expected_revision":1,"default_expire_after_days":1.5}`, `{"expected_revision":1}`, `{"expected_revision":1,"default_expire_after_days":"1"}`, `{"expected_revision":1,"inactivity_days":1}`} {
		if status, _ := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", body); status != http.StatusBadRequest {
			t.Fatalf("policy %s = %d", body, status)
		}
	}
	// A default of one day applies to browsers paired from now on, not to the first.
	status, document := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":1,"default_expire_after_days":1}`)
	if status != http.StatusOK || document["default_expire_after_days"] != float64(1) || document["revision"] != float64(2) {
		t.Fatalf("policy = %d %v", status, document)
	}
	// The first browser took Never at pairing: continuous use neither renews nor expires it.
	activatedAt := clock.Now()
	for range 4 {
		clock.Advance(12 * time.Hour)
		if status, _ := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/api/v1/snapshot", ""); status != http.StatusOK {
			t.Fatalf("visible client use after %v = %d", clock.Now().Sub(activatedAt), status)
		}
	}
	running.instance.authMu.Lock()
	client := running.instance.trust.Clients[0]
	running.instance.authMu.Unlock()
	if !client.LastActivatedAt.Equal(activatedAt) || client.ExpireAfterDays != nil {
		t.Fatalf("background traffic moved activation to %v, or the default reached an existing client (%v)", client.LastActivatedAt, client.ExpireAfterDays)
	}

	// The second browser copied one day at pairing; the third has seven days set.
	other, _ := signInBrowser(t, running)
	otherID, _, _ := strings.Cut(other.Value, ".")
	third, _ := signInBrowser(t, running)
	thirdID, _, _ := strings.Cut(third.Value, ".")
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/trusted-clients", "")
	status, document = settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/"+thirdID, `{"expected_revision":`+strconv.Itoa(int(view["revision"].(float64)))+`,"expire_after_days":7}`)
	if status != http.StatusOK {
		t.Fatalf("set seven days = %d %v", status, document)
	}
	running.instance.authMu.Lock()
	byID := map[string]*int64{}
	for _, row := range running.instance.trust.Clients {
		byID[row.ID] = row.ExpireAfterDays
	}
	running.instance.authMu.Unlock()
	if byID[firstID] != nil || byID[otherID] == nil || *byID[otherID] != 1 || byID[thirdID] == nil || *byID[thirdID] != 7 {
		t.Fatalf("per-client expiry = %v %v %v", byID[firstID], byID[otherID], byID[thirdID])
	}

	// Exactly one day after its last activation the second browser is stale; the third is not.
	clock.Advance(24*time.Hour - time.Nanosecond)
	_ = activateTestBrowser(t, running, third)
	clock.Advance(time.Nanosecond)
	response := activationRequest(t, running, other)
	_ = response.Body.Close()
	cleared := response.Cookies()
	if response.StatusCode != http.StatusUnauthorized || len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("stale activation = %s, cookies %#v", response.Status, cleared)
	}
	if bytes.Contains(readTrustFile(t, running), []byte(otherID)) {
		t.Fatal("expired row remains in the store")
	}
	// The first browser's activation is years past, and it never expires.
	_ = activateTestBrowser(t, running, cookie)
	// Seven days after its last activation the third browser is stale too.
	clock.Advance(7 * 24 * time.Hour)
	response = activationRequest(t, running, third)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("third client's stale return = %s", response.Status)
	}
}

func clientView(t *testing.T, view map[string]any, id string) map[string]any {
	t.Helper()
	for _, row := range view["clients"].([]any) {
		if client := row.(map[string]any); client["id"] == id {
			return client
		}
	}
	t.Fatalf("client %s not in %v", id, view)
	return nil
}

// PUT {id} takes a name, an expiry or both; the policy route sets only the
// default for browsers paired later.
func TestUpdateClientNameExpiryAndDefault(t *testing.T) {
	fixture := newCoreFixture(t)
	clock := newTestClock()
	running := startTestLauncher(t, fixture, Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)
	id, _, _ := strings.Cut(cookie.Value, ".")
	put := func(revision int, body string) (int, map[string]any) {
		return settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/"+id, `{"expected_revision":`+strconv.Itoa(revision)+body+`}`)
	}

	// Neither field, an expiry that is not positive, a string, a fraction: 400.
	for _, body := range []string{``, `,"expire_after_days":0`, `,"expire_after_days":-3`, `,"expire_after_days":"7"`, `,"expire_after_days":1.5`, `,"expire_after_days":false`, `,"name":"  "`, `,"name":"x","expire_after_days":0`} {
		if status, document := put(1, body); status != http.StatusBadRequest || errorCode(document) != "invalid_request" {
			t.Fatalf("body %q = %d %v", body, status, document)
		}
	}
	// Expiry only.
	status, document := put(1, `,"expire_after_days":30`)
	row, _ := document["client"].(map[string]any)
	if status != http.StatusOK || row["expire_after_days"] != float64(30) || row["name"] != "Test browser" || document["revision"] != float64(2) {
		t.Fatalf("expiry only = %d %v", status, document)
	}
	want := clock.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	if row["expires_at"] != want {
		t.Fatalf("expires_at = %v, want %s", row["expires_at"], want)
	}
	// Name only leaves the expiry alone.
	status, document = put(2, `,"name":"Desk"`)
	row, _ = document["client"].(map[string]any)
	if status != http.StatusOK || row["name"] != "Desk" || row["expire_after_days"] != float64(30) {
		t.Fatalf("name only = %d %v", status, document)
	}
	// Both at once, an explicit null meaning Never.
	status, document = put(3, `,"name":"Phone","expire_after_days":null`)
	row, _ = document["client"].(map[string]any)
	if status != http.StatusOK || row["name"] != "Phone" || row["expire_after_days"] != nil || row["expires_at"] != nil || document["revision"] != float64(4) {
		t.Fatalf("both = %d %v", status, document)
	}
	// A stale revision changes nothing and returns the current view.
	if status, document := put(1, `,"expire_after_days":5`); status != http.StatusConflict || errorCode(document) != "revision_conflict" || document["current"] == nil {
		t.Fatalf("stale = %d %v", status, document)
	}
	// An unrepresentable duration is accepted and has no expires_at.
	status, document = put(4, `,"expire_after_days":9223372036854775807`)
	row, _ = document["client"].(map[string]any)
	if status != http.StatusOK || row["expire_after_days"] != float64(9223372036854775807) || row["expires_at"] != nil {
		t.Fatalf("largest = %d %v", status, document)
	}
	// The policy route sets only the default.
	status, document = settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":5,"default_expire_after_days":90}`)
	if status != http.StatusOK || document["default_expire_after_days"] != float64(90) || document["revision"] != float64(6) {
		t.Fatalf("policy = %d %v", status, document)
	}
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/trusted-clients", "")
	if view["default_expire_after_days"] != float64(90) || clientView(t, view, id)["expire_after_days"] != float64(9223372036854775807) {
		t.Fatalf("view = %v", view)
	}
	// A browser paired now copies the default; changing it afterwards leaves that browser alone.
	paired := pairTestBrowser(t, running, "New browser")
	pairedID, _, _ := strings.Cut(paired.Value, ".")
	if status, document := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":7,"default_expire_after_days":null}`); status != http.StatusOK {
		t.Fatalf("clear default = %d %v", status, document)
	}
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/trusted-clients", "")
	if view["default_expire_after_days"] != nil || clientView(t, view, pairedID)["expire_after_days"] != float64(90) {
		t.Fatalf("copied default = %v", view)
	}
}

func v1Document(namespace, days string, clients ...string) string {
	return `{"version":1,"project_id":"prj_00000000000000000000000000","revision":5,"namespace":"` + namespace + `","inactivity_days":` + days + `,"clients":[` + strings.Join(clients, ",") + `]}`
}

func v1Client(id, name string) string {
	return `{"id":"wcl_` + strings.Repeat(id, 32) + `","name":"` + name + `","credential_sha256":"` + strings.Repeat("b", 64) +
		`","created_at":"2026-09-01T10:00:00Z","last_activated_at":"2026-09-20T10:00:00Z","last_used_at":"2026-09-21T10:00:00Z"}`
}

// A version 1 document is converted when read: each browser and the default
// take its one inactivity setting, and it is written back as version 2.
func TestVersion1TrustIsConvertedAndWrittenBack(t *testing.T) {
	fixture := newCoreFixture(t)
	for _, days := range []string{"7", "null"} {
		t.Run("days "+days, func(t *testing.T) {
			bootstrap := testBootstrap(t, fixture.socketPath)
			if err := os.MkdirAll(*bootstrap.ConfigPath, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(*bootstrap.ConfigPath, trustedClientsFile)
			namespace := strings.Repeat("a", 43)
			if err := os.WriteFile(path, []byte(v1Document(namespace, days, v1Client("c", "Laptop"), v1Client("d", "Phone"))), 0o600); err != nil {
				t.Fatal(err)
			}
			running := startTestLauncherFor(t, bootstrap, Options{})
			document, err := readTrust(path, bootstrap.ProjectID)
			if err != nil || document.Version != 2 || document.Revision != 5 || document.Namespace != namespace || len(document.Clients) != 2 {
				t.Fatalf("stored = %+v, %v", document, err)
			}
			data, _ := os.ReadFile(path)
			if bytes.Contains(data, []byte("inactivity_days")) {
				t.Fatalf("version 1 field survived: %s", data)
			}
			for _, value := range []*int64{document.DefaultExpireAfterDays, document.Clients[0].ExpireAfterDays, document.Clients[1].ExpireAfterDays} {
				if days == "null" && value != nil || days == "7" && (value == nil || *value != 7) {
					t.Fatalf("converted value %v for %s", value, days)
				}
			}
			if document.Clients[0].ExpireAfterDays != nil && document.Clients[0].ExpireAfterDays == document.Clients[1].ExpireAfterDays {
				t.Fatal("clients share one pointer")
			}
			// The running launcher holds the converted document too.
			if lockedTrust(running, func(instance *launcher) bool { return instance.trust.Version != 2 || len(instance.trust.Clients) != 2 }) {
				t.Fatal("the launcher did not keep the converted document")
			}
		})
	}
}

// A conversion that cannot be written stops the start and leaves the earlier
// file; one found inside a change answers trust_unwritable and leaves it too.
func TestVersion1ConversionWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	directory := *bootstrap.ConfigPath
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, trustedClientsFile)
	content := v1Document(strings.Repeat("a", 43), "7", v1Client("c", "Laptop"))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
	instance, err := newLauncher(bootstrap, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.start(); err == nil {
		_ = instance.shutdown()
		t.Fatal("started although the conversion could not be written")
	}
	if data, _ := os.ReadFile(path); string(data) != content {
		t.Fatalf("file changed: %s", data)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	// Started on a version 2 file, then a version 1 file with the same
	// namespace appears: the next change converts it, and a failed write is
	// trust_unwritable with the file untouched.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	running := startTestLauncherFor(t, bootstrap, Options{})
	cookie, csrf := signInBrowser(t, running)
	running.instance.authMu.Lock()
	namespace := running.instance.trust.Namespace
	running.instance.authMu.Unlock()
	content = v1Document(namespace, "7", v1Client("c", "Laptop"))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	if status, document := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":1,"default_expire_after_days":3}`); status != http.StatusInternalServerError || errorCode(document) != "trust_unwritable" {
		t.Fatalf("policy over an unwritable conversion = %d %v", status, document)
	}
	if data, _ := os.ReadFile(path); string(data) != content {
		t.Fatalf("file changed: %s", data)
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if status, document := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":1,"default_expire_after_days":3}`); status != http.StatusOK {
		t.Fatalf("policy once writable = %d %v", status, document)
	}
	document, err := readTrust(path, bootstrap.ProjectID)
	if err != nil || document.Version != 2 || document.DefaultExpireAfterDays == nil || *document.DefaultExpireAfterDays != 3 ||
		len(document.Clients) != 1 || document.Clients[0].ExpireAfterDays == nil || *document.Clients[0].ExpireAfterDays != 7 {
		t.Fatalf("converted = %+v, %v", document, err)
	}
}

// A malformed or foreign store is refused and preserved, never reset.
func TestMalformedTrustStoreIsPreserved(t *testing.T) {
	fixture := newCoreFixture(t)
	for name, content := range map[string]string{
		"syntax":        `{"version":1,`,
		"unknown field": `{"version":1,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","inactivity_days":null,"clients":[],"extra":true}`,
		"other project": `{"version":1,"project_id":"prj_99999999999999999999999999","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","inactivity_days":null,"clients":[]}`,
		"trailing":      `{"version":1,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","inactivity_days":null,"clients":[]} {}`,
		"v2 unknown":    `{"version":2,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","default_expire_after_days":null,"clients":[],"extra":true}`,
		"v2 old field":  `{"version":2,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","inactivity_days":null,"clients":[]}`,
		"v2 bad days":   `{"version":2,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","default_expire_after_days":0,"clients":[]}`,
		"v1 new field":  `{"version":1,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","default_expire_after_days":null,"clients":[]}`,
		"version 3":     `{"version":3,"project_id":"prj_00000000000000000000000000","revision":0,"namespace":"` + strings.Repeat("a", 43) + `","default_expire_after_days":null,"clients":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			bootstrap := testBootstrap(t, fixture.socketPath)
			if err := os.MkdirAll(*bootstrap.ConfigPath, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(*bootstrap.ConfigPath, trustedClientsFile)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			instance, err := newLauncher(bootstrap, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := instance.start(); err == nil {
				_ = instance.shutdown()
				t.Fatal("started with a malformed trust store")
			}
			if data, _ := os.ReadFile(path); string(data) != content {
				t.Fatalf("store rewritten to %q", data)
			}
			// The failed start released its lock.
			release, err := acquireServerLock(*bootstrap.ConfigPath)
			if err != nil {
				t.Fatalf("lock after failed start: %v", err)
			}
			release()
		})
	}
}

// A store that cannot be written trusts nothing and consumes nothing.
func TestUnwritableStoreTrustsNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	cookie, csrf := signInBrowser(t, running)
	directory := *running.instance.bootstrap.ConfigPath
	before := readTrustFile(t, running)
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })

	code := currentPairingCode(running)
	response := pairRequest(t, nil, running, "Blocked", code)
	var document map[string]any
	_ = json.NewDecoder(response.Body).Decode(&document)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusInternalServerError || errorCode(document) != "trust_unwritable" || len(response.Cookies()) != 0 {
		t.Fatalf("pair on unwritable store = %s %v", response.Status, document)
	}
	if currentPairingCode(running) != code || lockedTrust(running, func(instance *launcher) bool {
		return instance.pairing.failures != 0 || len(instance.trust.Clients) != 1
	}) {
		t.Fatalf("failed write consumed the code or changed trust")
	}
	if status, document := settingsRequest(t, running, cookie, csrf, http.MethodPut, "/trusted-clients/policy", `{"expected_revision":1,"default_expire_after_days":3}`); status != http.StatusInternalServerError || errorCode(document) != "trust_unwritable" {
		t.Fatalf("policy on unwritable store = %d %v", status, document)
	}
	if lockedTrust(running, func(instance *launcher) bool { return instance.trust.DefaultExpireAfterDays != nil }) {
		t.Fatal("failed write changed the in-memory policy")
	}
	if after := readTrustFile(t, running); !bytes.Equal(before, after) {
		t.Fatalf("store changed: %s", after)
	}
}

// Use times are kept in memory and written at orderly shutdown, without a
// revision change.
func TestShutdownRecordsUseTimes(t *testing.T) {
	fixture := newCoreFixture(t)
	clock := newTestClock()
	running := startTestLauncher(t, fixture, Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)
	clock.Advance(time.Hour)
	if status, _ := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/api/v1/snapshot", ""); status != http.StatusOK {
		t.Fatalf("snapshot = %d", status)
	}
	if err := running.instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	document, err := readTrust(running.instance.trustPath(), running.instance.bootstrap.ProjectID)
	if err != nil || len(document.Clients) != 1 || !document.Clients[0].LastUsedAt.Equal(clock.Now()) || document.Revision != 1 {
		t.Fatalf("stored = %+v, %v", document, err)
	}
}
