package webui

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A-1: a late pairing starts a full lifetime independently of the fixed
// wrong-code window. Crossing that window resets guesses, not the code.
func TestPaircodeLatePairingFullLifetime(t *testing.T) {
	clock := newTestClock()
	running := startTestLauncher(t, newCoreFixture(t), Options{Now: clock.Now})
	cookie, csrf := signInBrowser(t, running)
	start := clock.Now()
	clock.Advance(9*time.Minute + 30*time.Second)
	if status, _ := pairStatusCode(t, running, "!"); status != http.StatusForbidden {
		t.Fatalf("wrong code = %d", status)
	}
	_ = pairTestBrowser(t, running, "Late browser")
	code := currentPairingCode(running)
	_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	expiry := start.Add(19*time.Minute + 30*time.Second)
	if view["expires_at"] != expiry.Format(time.RFC3339Nano) || view["reset_at"] != start.Add(10*time.Minute).Format(time.RFC3339Nano) || view["remaining_ms"] != float64((10*time.Minute).Milliseconds()) || view["window_ms"] != float64((10*time.Minute).Milliseconds()) {
		t.Errorf("late code lifetime = %v; want expiry %v and full ten minutes", view, expiry)
	}
	if status := running.instance.pairingStatus(); !strings.Contains(status, "(until "+expiry.Local().Format("15:04:05")+")") {
		t.Errorf("terminal expiry = %q", status)
	}
	clock.Advance(30 * time.Second)
	_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
	if view["code"] != code || view["failed_attempts"] != float64(0) || view["reset_at"] != start.Add(20*time.Minute).Format(time.RFC3339Nano) || view["expires_at"] != expiry.Format(time.RFC3339Nano) {
		t.Errorf("window reset changed code/expiry or kept failures: %v", view)
	}
	clock.Advance(9 * time.Minute)
	if status, doc := pairStatusCode(t, running, code); status != http.StatusOK {
		t.Fatalf("code at minute 19 = %d %v", status, doc)
	}
}

// A-2: lockout counts all callers' guesses and ends at the fixed reset.
// An unexpired code returns; a code expiring during lockout is replaced.
func TestPaircodeLockoutReset(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "expired"
		if late {
			name = "unexpired"
		}
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			running := startTestLauncher(t, newCoreFixture(t), Options{Now: clock.Now})
			cookie, csrf := signInBrowser(t, running)
			start := clock.Now()
			if late {
				clock.Advance(9 * time.Minute)
				_ = pairTestBrowser(t, running, "Late browser")
			}
			code := currentPairingCode(running)
			for range pairingMaxFailures {
				if status, _ := pairStatusCode(t, running, "!"); status != http.StatusForbidden {
					t.Fatalf("wrong code = %d", status)
				}
			}
			if status, doc := pairStatusCode(t, running, code); status != http.StatusTooManyRequests || errorCode(doc) != "pairing_locked" || doc["error"].(map[string]any)["reset_at"] != start.Add(10*time.Minute).Format(time.RFC3339Nano) {
				t.Fatalf("lockout = %d %v", status, doc)
			}
			_, view := settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
			if view["locked"] != true || view["code"] != nil || view["remaining_ms"] != float64(start.Add(10*time.Minute).Sub(clock.Now()).Milliseconds()) {
				t.Fatalf("locked view = %v", view)
			}
			clock.Advance(start.Add(10 * time.Minute).Sub(clock.Now()))
			_, view = settingsRequest(t, running, cookie, csrf, http.MethodGet, "/pairing-code", "")
			if view["locked"] != false || view["failed_attempts"] != float64(0) || view["code"] == nil {
				t.Fatalf("unlocked view = %v", view)
			}
			if (view["code"] == code) != late {
				t.Fatalf("code after reset = %v, previous %s, unexpired %t", view, code, late)
			}
			if status, doc := pairStatusCode(t, running, view["code"].(string)); status != http.StatusOK {
				t.Fatalf("pair after reset = %d %v", status, doc)
			}
		})
	}
}

// A-3: a consumed code and an expired code each use a wrong-code guess.
func TestPaircodeUsedAndExpiredRefused(t *testing.T) {
	clock := newTestClock()
	running := startTestLauncher(t, newCoreFixture(t), Options{Now: clock.Now})
	used := currentPairingCode(running)
	_ = pairTestBrowser(t, running, "First browser")
	if status, doc := pairStatusCode(t, running, used); status != http.StatusForbidden || errorCode(doc) != "pairing_code_invalid" {
		t.Fatalf("used code = %d %v", status, doc)
	}
	expired := currentPairingCode(running)
	clock.Advance(10 * time.Minute)
	if status, doc := pairStatusCode(t, running, expired); status != http.StatusForbidden || errorCode(doc) != "pairing_code_invalid" {
		t.Fatalf("expired code = %d %v", status, doc)
	}
	if lockedTrust(running, func(instance *launcher) bool { return instance.pairing.failures != 1 }) {
		t.Fatal("expired code was not counted as a wrong guess")
	}
}
