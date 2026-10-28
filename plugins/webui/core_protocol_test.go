package webui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const roomTooOldSentence = "This app needs a newer Teamup room. Update Teamup in this project to continue."

// A room below the launcher's minimum is refused after it issued a session:
// that session is closed, the refusal is remembered, and no second bootstrap
// is made until the launcher restarts.
func TestCoreClientRefusesARoomBelowItsMinimumAndRemembersIt(t *testing.T) {
	fixture := newCoreFixture(t)
	fixture.roomProtocol.Store(`"connector_protocol":0,"min_connector_protocol":1,`)
	client := newCoreClient(fixture.socketPath, nil)
	ctx, cancel := context.WithTimeout(testBrowserContext(), 2*time.Second)
	defer cancel()
	err := client.bootstrapOperator(ctx)
	var tooOld *errRoomTooOld
	if !errors.As(err, &tooOld) || err.Error() != roomTooOldSentence || tooOld.Room != 0 || tooOld.Minimum != 1 {
		t.Fatalf("bootstrap err = %v, want errRoomTooOld{0,1}", err)
	}
	if fixture.bootstraps.Load() != 1 || fixture.closes.Load() != 1 {
		t.Fatalf("bootstraps=%d closes=%d, want the issued session closed once", fixture.bootstraps.Load(), fixture.closes.Load())
	}
	// The refusal is launcher-wide: another pair must not bootstrap.
	ctx = withBrowserConnection(ctx, testClientID, strings.Repeat("b", 32), strings.Repeat("c", 32))
	if _, err := client.operatorHandle(ctx, intentPassive); !errors.As(err, &tooOld) {
		t.Fatalf("operatorHandle err = %v, want the remembered refusal", err)
	}
	if _, err := client.authorizedRequest(ctx, http.MethodGet, "/v1/snapshot", nil, nil, intentPassive); !errors.As(err, &tooOld) {
		t.Fatalf("authorizedRequest err = %v, want the remembered refusal", err)
	}
	if fixture.bootstraps.Load() != 1 {
		t.Fatalf("bootstraps = %d, want no second bootstrap", fixture.bootstraps.Load())
	}
}

// A room that predates the field answers without connector_protocol: protocol 1.
func TestCoreClientReadsAMissingRoomProtocolAsOne(t *testing.T) {
	fixture := newCoreFixture(t)
	client := newCoreClient(fixture.socketPath, nil)
	ctx, cancel := context.WithTimeout(testBrowserContext(), 2*time.Second)
	defer cancel()
	if err := client.bootstrapOperator(ctx); err != nil {
		t.Fatalf("a room without connector_protocol was refused: %v", err)
	}
}

func TestCheckRoomProtocolTable(t *testing.T) {
	original := minRoomProtocolValue
	t.Cleanup(func() { minRoomProtocolValue = original })
	one, two, zero := 1, 2, 0
	for _, test := range []struct {
		minimum int
		room    *int
		refused bool
	}{{1, nil, false}, {1, &zero, true}, {1, &one, false}, {1, &two, false}, {2, &one, true}, {2, nil, true}, {2, &two, false}} {
		minRoomProtocolValue = test.minimum
		err := checkRoomProtocol(roomProtocolOrOne(test.room))
		if (err != nil) != test.refused {
			t.Fatalf("minimum %d room %v: err = %v, refused = %v", test.minimum, test.room, err, test.refused)
		}
	}
}

// The page learns the refusal through the launcher's single proxy site: 409,
// code room_too_old, the sentence as the message, the numbers only in details.
func TestProxyAnswersARoomBelowTheMinimumWithRoomTooOld(t *testing.T) {
	fixture := newCoreFixture(t)
	fixture.roomProtocol.Store(`"connector_protocol":0,"min_connector_protocol":1,`)
	running := startTestLauncher(t, fixture, Options{})
	cookie := pairTestBrowser(t, running, "Laptop")
	activateTestBrowser(t, running, cookie)
	response, err := http.DefaultClient.Do(browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusConflict || !bytes.Contains(body, []byte(`"code":"room_too_old"`)) ||
		!bytes.Contains(body, []byte(`"message":"`+roomTooOldSentence+`"`)) || !bytes.Contains(body, []byte(`"details":{"min_room_protocol":1,"room_protocol":0}`)) {
		t.Fatalf("proxy answer = %s %s", response.Status, body)
	}
	// A second request does not bootstrap again.
	response, err = http.DefaultClient.Do(browserRequest(t, http.MethodGet, running.baseURL+"/api/v1/snapshot", cookie, nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusConflict || fixture.bootstraps.Load() != 1 {
		t.Fatalf("second answer = %s, bootstraps = %d", response.Status, fixture.bootstraps.Load())
	}
}
