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
