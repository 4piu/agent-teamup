package webui

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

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
