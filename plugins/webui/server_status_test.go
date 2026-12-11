package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

func TestFailedPairingPublishesRollover(t *testing.T) {
	for _, failure := range []string{"pairing_unavailable", "trust_unwritable"} {
		t.Run(failure, func(t *testing.T) {
			clock := newTestClock()
			running := startTestLauncherFor(t, testBootstrap(t, ""), Options{Now: clock.Now})
			instance := running.instance
			entropyBytes := pairingCodeLength
			if failure == "trust_unwritable" {
				entropyBytes += pairingCodeLength + 16 + randomTokenBytes
				if err := os.WriteFile(instance.trustPath(), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			instance.authMu.Lock()
			instance.options.Entropy = bytes.NewReader(bytes.Repeat([]byte{1}, entropyBytes))
			instance.authMu.Unlock()
			clock.Advance(pairingWindow)
			status, response := pairStatusCode(t, running, "11111111")
			if status != http.StatusInternalServerError || errorCode(response) != failure {
				t.Fatalf("failed pairing = %d %v, want %s", status, response, failure)
			}
			data, err := os.ReadFile(instance.serverStatusPath())
			if err != nil {
				t.Fatal(err)
			}
			var document webserver.Document
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			if document.Pairing.State != "code" || document.Pairing.Code != "11111111" ||
				!document.Pairing.Until.Equal(clock.Now().Add(pairingWindow)) {
				t.Fatalf("status did not publish the rolled-over code: %+v", document.Pairing)
			}
		})
	}
}

func TestServerStatusTracksPairingAndIsRemovedOnStop(t *testing.T) {
	clock := newTestClock()
	entropy := &switchableEntropy{}
	running := startTestLauncherFor(t, testBootstrap(t, ""), Options{
		Listen: "127.0.0.1:0", Now: clock.Now, Entropy: entropy,
	})
	instance := running.instance
	path := instance.serverStatusPath()
	started := clock.Now().UTC()
	readStatus := func(state string, until time.Time) (webserver.Document, os.FileInfo) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got webserver.Document
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("status mode %o, want 600", info.Mode().Perm())
		}
		if got.FormatVersion != 1 || got.PID != os.Getpid() || got.Listen != instance.listen ||
			got.Address != instance.publicAddress || !got.StartedAt.Equal(started) ||
			got.Pairing.State != state || !got.Pairing.Until.Equal(until) {
			t.Fatalf("unexpected status %+v, want pairing %s until %s", got, state, until)
		}
		if (state == "code" && got.Pairing.Code != instance.pairing.code) || (state != "code" && got.Pairing.Code != "") {
			t.Fatalf("unexpected pairing code in state %s", state)
		}
		return got, info
	}

	_, firstFile := readStatus("code", started.Add(pairingWindow))
	clock.Advance(pairingWindow)
	response := pairRequest(t, http.DefaultClient, running, "Browser", "")
	response.Body.Close()
	_, renewedFile := readStatus("code", clock.Now().Add(pairingWindow))
	if os.SameFile(firstFile, renewedFile) {
		t.Error("status was rewritten in place")
	}
	for attempt := 1; attempt < pairingMaxFailures; attempt++ {
		response := pairRequest(t, http.DefaultClient, running, "Browser", "")
		response.Body.Close()
	}
	readStatus("locked", clock.Now().Add(pairingWindow))
	clock.Advance(pairingWindow)
	response = pairRequest(t, http.DefaultClient, running, "Browser", "")
	response.Body.Close()
	readStatus("code", clock.Now().Add(pairingWindow))
	entropy.fail.Store(true)
	clock.Advance(pairingWindow)
	response = pairRequest(t, http.DefaultClient, running, "Browser", "")
	response.Body.Close()
	readStatus("unavailable", clock.Now().Add(pairingWindow))
	if err := instance.shutdown(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status file after stop: %v", err)
	}
}
