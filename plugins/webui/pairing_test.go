package webui

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPairingCodeShapeAndNormalization(t *testing.T) {
	code, err := newPairingCode(rand.Reader)
	if err != nil || len(code) != pairingCodeLength || strings.Trim(code, pairingAlphabet) != "" {
		t.Fatalf("code = %q, %v", code, err)
	}
	if display := displayPairingCode("ABCD1234"); display != "ABCD-1234" {
		t.Fatalf("display = %q", display)
	}
	for input, want := range map[string]string{"ABCD-1234": "ABCD1234", "abcd 1234": "ABCD1234", " a-b-c-d 1 2 3 4 ": "ABCD1234"} {
		if got, ok := normalizePairingCode(input); !ok || got != want {
			t.Errorf("normalize(%q) = %q, %t", input, got, ok)
		}
	}
	for _, input := range []string{"ABCD123", "ABCD12345", "ABCD123I", "ABCD123L", "ABCD123O", "ABCD123U", "ABCD_1234", "ＡBCD1234", "ABCD\t1234"} {
		if _, ok := normalizePairingCode(input); ok {
			t.Errorf("normalize(%q) accepted", input)
		}
	}
}

func pairStatusCode(t *testing.T, running runningLauncher, code string) (int, map[string]any) {
	t.Helper()
	response := pairRequest(t, nil, running, "Browser", code)
	defer response.Body.Close()
	var document map[string]any
	_ = json.NewDecoder(response.Body).Decode(&document)
	return response.StatusCode, document
}

// Ten failed guesses per window are shared by every caller and code
// generation; a success replaces the code without resetting them; the next
// window, starting exactly at the end of this one, renews both.
func TestPairingLockoutSharedAndScheduledReset(t *testing.T) {
	fixture := newCoreFixture(t)
	clock := newTestClock()
	running := startTestLauncher(t, fixture, Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)

	for range 4 {
		if status, document := pairStatusCode(t, running, "0000-0000"); status != http.StatusForbidden || errorCode(document) != "pairing_code_invalid" {
			t.Fatalf("wrong code = %d %v", status, document)
		}
	}
	// Malformed codes are guesses too; malformed envelopes are not.
	if status, _ := pairStatusCode(t, running, "!"); status != http.StatusForbidden {
		t.Fatalf("malformed code = %d", status)
	}
	request := browserRequest(t, http.MethodPost, running.entryURL+"/pair", nil, strings.NewReader(`{"name":"x","code":"0000-0000","extra":1}`))
	request.Header.Set("Origin", running.origin)
	request.Header.Set("Content-Type", "application/json")
	if response, err := http.DefaultClient.Do(request); err != nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed envelope = %v, %v", response, err)
	} else {
		_ = response.Body.Close()
	}

	old := currentPairingCode(running)
	_ = pairTestBrowser(t, running, "Second")
	if currentPairingCode(running) == old {
		t.Fatal("a successful pair did not replace the code")
	}
	if status, _ := pairStatusCode(t, running, old); status != http.StatusForbidden {
		t.Fatalf("consumed code = %d", status)
	}
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["failed_attempts"] != float64(6) || view["attempts_remaining"] != float64(4) || view["locked"] != false || view["code"] != currentPairingCode(running) {
		t.Fatalf("view after success = %v", view)
	}
	// The window's length and what is left of it come from the server's clock.
	running.instance.authMu.Lock()
	window, left := running.instance.options.PairingWindow.Milliseconds(), running.instance.pairing.windowEnd.Sub(clock.Now()).Milliseconds()
	running.instance.authMu.Unlock()
	if view["window_ms"] != float64(window) || view["remaining_ms"] != float64(left) || left <= 0 || left > window {
		t.Fatalf("window_ms/remaining_ms = %v/%v, want %d/%d", view["window_ms"], view["remaining_ms"], window, left)
	}
	for range 4 {
		_, _ = pairStatusCode(t, running, "0000-0000")
	}
	locked, document := pairStatusCode(t, running, currentPairingCode(running))
	if locked != http.StatusTooManyRequests || errorCode(document) != "pairing_locked" {
		t.Fatalf("correct code while locked = %d %v", locked, document)
	}
	resetAt, _ := document["error"].(map[string]any)["reset_at"].(string)
	if lockedTrust(running, func(instance *launcher) bool { return resetAt != instance.pairing.windowEnd.Format(time.RFC3339Nano) }) {
		t.Fatalf("reset_at = %q", resetAt)
	}
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["code"] != nil || view["locked"] != true || view["attempts_remaining"] != float64(0) {
		t.Fatalf("locked view = %v", view)
	}
	// Locked, the time left is the time until pairing reopens, and it falls with the clock.
	lockedLeft := view["remaining_ms"].(float64)
	clock.Advance(90 * time.Second)
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["window_ms"] != float64(window) || view["remaining_ms"] != lockedLeft-90000 {
		t.Fatalf("locked countdown = %v/%v after %v", view["window_ms"], view["remaining_ms"], lockedLeft)
	}
	// Exhaustion affects new pairing, not trusted use.
	if status, _ := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/api/v1/snapshot", ""); status != http.StatusOK {
		t.Fatalf("trusted use while locked = %d", status)
	}

	running.instance.authMu.Lock()
	remaining := running.instance.pairing.windowEnd.Sub(clock.Now())
	running.instance.authMu.Unlock()
	clock.Advance(remaining - time.Nanosecond)
	if status, _ := pairStatusCode(t, running, currentPairingCode(running)); status != http.StatusTooManyRequests {
		t.Fatalf("just before reset = %d", status)
	}
	clock.Advance(time.Nanosecond)
	_ = pairTestBrowser(t, running, "After reset")
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["failed_attempts"] != float64(0) || view["locked"] != false {
		t.Fatalf("view after reset = %v", view)
	}
}

// Concurrent pairs with one code: exactly one wins; the rest are guesses.
func TestConcurrentPairConsumesCodeOnce(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	code := currentPairingCode(running)
	const contenders = 8
	statuses := make(chan int, contenders)
	var group sync.WaitGroup
	for range contenders {
		group.Add(1)
		go func() {
			defer group.Done()
			response := pairRequest(t, nil, running, "Racer", code)
			_ = response.Body.Close()
			statuses <- response.StatusCode
		}()
	}
	group.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if counts[http.StatusOK] != 1 || counts[http.StatusForbidden] != contenders-1 {
		t.Fatalf("statuses = %v", counts)
	}
	if lockedTrust(running, func(instance *launcher) bool { return len(instance.trust.Clients) != 1 }) {
		t.Fatal("more than one client trusted")
	}
}

// switchableEntropy fails while fail is set.
type switchableEntropy struct{ fail atomic.Bool }

func (entropy *switchableEntropy) Read(buffer []byte) (int, error) {
	if entropy.fail.Load() {
		return 0, errors.New("entropy unavailable")
	}
	return rand.Read(buffer)
}

// Entropy failure trusts nothing and never reuses an expired code: a match
// keeps its code, a window without a code shows pairing unavailable.
func TestPairingEntropyFailure(t *testing.T) {
	fixture := newCoreFixture(t)
	clock := newTestClock()
	entropy := &switchableEntropy{}
	var output safeBuffer
	running := startTestLauncher(t, fixture, Options{Now: clock.Now, Entropy: entropy, Output: &output})
	code := currentPairingCode(running)
	entropy.fail.Store(true)
	status, document := pairStatusCode(t, running, code)
	if status != http.StatusInternalServerError || errorCode(document) != "pairing_unavailable" || currentPairingCode(running) != code ||
		lockedTrust(running, func(instance *launcher) bool {
			return len(instance.trust.Clients) != 0 || instance.pairing.failures != 0
		}) {
		t.Fatalf("entropy failure at match = %d %v", status, document)
	}
	clock.Advance(pairingWindow)
	if got := currentPairingCode(running); got != "" {
		t.Fatalf("code without entropy = %q", got)
	}
	if status, document := pairStatusCode(t, running, code); status != http.StatusServiceUnavailable || errorCode(document) != "pairing_unavailable" {
		t.Fatalf("pair without a code = %d %v", status, document)
	}
	if status := running.instance.pairingStatus(); !strings.Contains(status, "pairing unavailable until") {
		t.Fatalf("status = %q", status)
	}
	entropy.fail.Store(false)
	clock.Advance(pairingWindow)
	if got := currentPairingCode(running); got == "" || got == code {
		t.Fatalf("code after entropy returns = %q", got)
	}
}

// The public entry and unknown GETs issue nothing and reveal no code or
// namespace.
func TestPublicEntryIssuesNothing(t *testing.T) {
	fixture := newCoreFixture(t)
	running := startTestLauncher(t, fixture, Options{})
	code := currentPairingCode(running)
	for _, route := range []string{"/", "/entry", "/app.js", "/pairing-code", "/trusted-clients", "/browser-session", "/c/", "/bootstrap"} {
		response, err := http.Get(running.entryURL + route)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		body := string(data)
		if strings.Contains(body, running.instance.trust.Namespace) || strings.Contains(body, code) || strings.Contains(body, strings.ReplaceAll(code, "-", "")) {
			t.Fatalf("%s revealed the namespace or code", route)
		}
		if route != "/" && route != "/entry" && route != "/app.js" && response.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %s", route, response.Status)
		}
	}
	if currentPairingCode(running) != code {
		t.Fatal("a GET changed the code")
	}
	// The removed fragment entry has no fallback.
	request := browserRequest(t, http.MethodPost, running.entryURL+"/bootstrap", nil, strings.NewReader(`{"secret":"x"}`))
	request.Header.Set("Origin", running.origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /bootstrap = %s", response.Status)
	}
}

func TestPairingStatusOutput(t *testing.T) {
	clock := newTestClock()
	for _, terminal := range []bool{false, true} {
		var output safeBuffer
		instance := &launcher{options: Options{Now: clock.Now, Entropy: rand.Reader, PairingWindow: pairingWindow, Terminal: terminal},
			output: &output, publicAddress: "http://127.0.0.1:7326/"}
		instance.startPairingLocked(clock.Now())
		instance.printPairingStatus(true)
		instance.printPairingStatus(true)
		instance.notice("Notice %d", 1)
		instance.pairing.failures = pairingMaxFailures
		instance.printPairingStatus(true)
		instance.endStatus()
		instance.notice("Web UI stopped.")
		text := output.String()
		code := displayPairingCode(instance.pairing.code)
		if terminal {
			want := "\r\x1b[2KTeamup Web UI: http://127.0.0.1:7326/ · pairing code " + code
			if !strings.HasPrefix(text, want) || !strings.Contains(text, "\r\x1b[2KNotice 1\n") || !strings.Contains(text, "pairing locked until") ||
				!strings.HasSuffix(text, "\r\x1b[2KWeb UI stopped.\n") {
				t.Errorf("terminal output = %q", text)
			}
			continue
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		if strings.Contains(text, "\x1b") || len(lines) != 4 || !strings.HasPrefix(lines[0], "Teamup Web UI: http://127.0.0.1:7326/ · pairing code "+code+" (until ") ||
			lines[1] != "Notice 1" || !strings.Contains(lines[2], "pairing locked until") || lines[3] != "Web UI stopped." {
			t.Errorf("plain output = %q", text)
		}
	}
}
