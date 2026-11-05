package localroom

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestReviewerDelivtraceAcceptanceWatermark(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.add("urgent", 40)
	f.pump()
	if f.actor.record.DeliveredThrough != 1 {
		t.Fatal(f.actor.record)
	}
	found := false
	for _, line := range *lines {
		if strings.HasPrefix(line, "land_started bat_") && strings.HasSuffix(line, ", delivered through 1") {
			found = true
		}
	}
	if !found {
		t.Fatalf("delivery advanced without its T-2 acceptance watermark: %q", *lines)
	}
}

type reviewerTraceTransport func(*http.Request) (*http.Response, error)

func (f reviewerTraceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReviewerDelivtraceHoldTable(t *testing.T) {
	t.Run("normal-delay", func(t *testing.T) {
		f := newActorFixture(t)
		lines := f.traced()
		f.add("normal", 40)
		f.pump()
		if !reviewerTraceHasPrefix(*lines, "held: waiting for the normal delay until ") {
			t.Fatalf("normal policy wait unnamed: %q", *lines)
		}
	})
	t.Run("low-mail-off", func(t *testing.T) {
		f := newActorFixture(t)
		lines := f.traced()
		cfg := f.room.deliverySettings()
		cfg.LowDelayMS = -1
		snapshot, err := settings.NewSnapshot(cfg)
		if err != nil {
			t.Fatal(err)
		}
		f.room.session.settings = snapshot
		f.add("low", 40)
		f.pump()
		if !reviewerTraceHasPrefix(*lines, "held: nothing due: low mail off") {
			t.Fatalf("disabled low mail unnamed: %q", *lines)
		}
	})
	t.Run("message-read-failure", func(t *testing.T) {
		f := newActorFixture(t)
		lines := f.traced()
		base := f.room.session.client.Transport
		f.room.session.client.Transport = reviewerTraceTransport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/messages") {
				return nil, errors.New("connection refused")
			}
			return base.RoundTrip(r)
		})
		f.add("urgent", 40)
		f.pump()
		if !reviewerTraceHasPrefix(*lines, "held: couldn't read waiting mail: ") {
			t.Fatalf("failed message read unnamed: %q", *lines)
		}
	})
	t.Run("pending-save", func(t *testing.T) {
		f := newActorFixture(t)
		lines := f.traced()
		f.backend.saveStatus = 500
		f.add("urgent", 40)
		f.pump()
		f.pump()
		if f.actor.pending == nil {
			t.Fatal("expected pending save")
		}
		if !reviewerTraceHasPrefix(*lines, "held: saving the delivery record, retry at ") {
			t.Fatalf("pending save misnamed: %q", *lines)
		}
	})
}

func reviewerTraceHasPrefix(lines []string, prefix string) bool {
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func TestReviewerDelivtraceFreshSaveFailureNamesHold(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	f.backend.saveStatus = 500
	f.add("urgent", 40)
	f.pump()
	if f.actor.pending == nil || f.port.submissions != 0 {
		t.Fatalf("expected a failed save before handover")
	}
	if !reviewerTraceHasPrefix(*lines, "held: saving the delivery record, retry at ") {
		t.Fatalf("first failed-save step ended without a hold: %q", *lines)
	}
}

func TestReviewerDelivtraceReadErrorPrivacy(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	base := f.room.session.client.Transport
	f.room.session.client.Transport = reviewerTraceTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			return nil, errors.New("provider /outside/project/private: token=PRIVATE_SENTINEL\nforged trace row")
		}
		return base.RoundTrip(r)
	})
	f.add("urgent", 40)
	f.pump()
	got := strings.Join(*lines, "\n")
	if strings.Contains(got, "PRIVATE_SENTINEL") || strings.Contains(got, "/outside/project") {
		t.Fatalf("raw read error entered trace: %s", got)
	}
}

func TestReviewerDelivtracePauseDuringSaveNamesHold(t *testing.T) {
	f := newActorFixture(t)
	lines := f.traced()
	base := f.room.session.client.Transport
	f.room.session.client.Transport = reviewerTraceTransport(func(r *http.Request) (*http.Response, error) {
		response, err := base.RoundTrip(r)
		if err == nil && r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/client-record") {
			f.room.mu.Lock()
			f.room.contextSnapshot.Members[0].MailPaused = true
			f.room.mu.Unlock()
		}
		return response, err
	})
	f.add("urgent", 40)
	f.pump()
	if f.actor.record.Batch == nil || f.port.submissions != 0 {
		t.Fatalf("expected saved batch blocked by pause before handover")
	}
	if !reviewerTraceHasPrefix(*lines, "held: mail paused") {
		t.Fatalf("fresh submission discarded its hold reason: %q", *lines)
	}
}
