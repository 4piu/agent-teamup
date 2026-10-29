package localroom

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestForegroundDisconnectedWaitsThirtySecondsWithoutRetiredText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		room := testRoom(&http.Client{})
		room.session.handle = ""
		room.connected = false
		room.connectionState = connectionReconnecting
		start := time.Now()
		err := room.do(context.Background(), "GET", "/v1/project", nil, nil, nil)
		const want = "The room isn't reachable right now. Try again."
		if err == nil || err.Error() != want || time.Since(start) != 30*time.Second {
			t.Fatalf("err=%v waited=%s", err, time.Since(start))
		}
	})
}

func TestInitialAttachStartsRoomEvenWithPassiveSetup(t *testing.T) {
	core := newFakeCore(t)
	core.running = false
	useConnect(t, core.connect)
	ctx, cancel := context.WithTimeout(connectorchat.Passive(context.Background()), 2*time.Second)
	defer cancel()
	room, err := New(ctx, testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := room.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	probes, ensures, _, _ := core.counts()
	if probes != 0 || ensures != 1 {
		t.Fatalf("probes=%d ensures=%d", probes, ensures)
	}
}

func TestForegroundSkipsBackoffAndRequestsEnsureFromActor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core := newFakeCore(t)
		core.running = false
		room := testRoom(core.client())
		room.attachment.MemberID = dormantMember
		room.session = session{generation: 1}
		room.connected = false
		room.connectionState = connectionReconnecting
		room.ctx, room.cancel = context.WithCancel(context.Background())
		defer room.Close(context.Background())
		room.connectSession = core.connect
		room.group.Add(1)
		go func() { defer room.group.Done(); room.connectionLoop(connectorchat.Passive(room.ctx)) }()
		synctest.Wait()
		start := time.Now()
		err := room.do(context.Background(), "GET", "/v1/project", nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 0 {
			t.Fatalf("foreground waited for backoff: %s", elapsed)
		}
		_, ensures, _, _ := core.counts()
		if ensures != 1 {
			t.Fatalf("actor Ensure count=%d", ensures)
		}
		if err := room.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestForegroundStoppedPreservesRefusal(t *testing.T) {
	room := testRoom(&http.Client{})
	room.markFenced(ErrNotEnrolled)
	if err := room.do(context.Background(), "GET", "/v1/project", nil, nil, nil); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("stopped=%v", err)
	}
}

func TestForegroundOpenRetryEnsuresWithoutReplacingIssuedHandle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		opens, ensures, attaches := 0, 0, 0
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/v1/sessions/agent":
				attaches++
				t.Error("issued handle replaced")
				return responseWith(500, `{}`), nil
			case "/v1/events":
				opens++
				if opens == 1 {
					return responseWith(500, `{"error":{"code":"fault"}}`), nil
				}
				if req.Header.Get("Authorization") != "TeamupSession ses_test" {
					t.Error("stream lost held handle")
				}
				reader, writer := io.Pipe()
				go func() { <-req.Context().Done(); writer.CloseWithError(req.Context().Err()) }()
				response := responseWith(200, "")
				response.Header.Set("Content-Type", "text/event-stream")
				response.Body = reader
				return response, nil
			}
			return responseWith(200, `{}`), nil
		})}
		room := testRoom(client)
		room.ctx = ctx
		room.cancel = cancel
		room.connected = false
		room.connectionState = connectionReconnecting
		defer room.Close(context.Background())
		room.connectSession = func(ctx context.Context, _ Options) (*http.Client, error) {
			if connectorchat.IsPassive(ctx) {
				t.Error("foreground retry only probed")
			}
			ensures++
			return client, nil
		}
		room.group.Add(1)
		go func() { defer room.group.Done(); room.connectionLoop(connectorchat.Passive(ctx)) }()
		synctest.Wait()
		start := time.Now()
		generation, err := room.doOnSession(context.Background(), "GET", "/v1/project", nil, nil, nil)
		if err != nil || generation != 1 || ensures != 1 || attaches != 0 || time.Since(start) != 0 {
			t.Fatalf("err=%v gen=%d ensures=%d attaches=%d elapsed=%s", err, generation, ensures, attaches, time.Since(start))
		}
	})
}

func TestExitDeleteStopsAtTwoSecondsAndDoesNotRepeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		room := testRoom(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			<-req.Context().Done()
			return nil, req.Context().Err()
		})})
		start := time.Now()
		err := room.Close(context.Background())
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 2*time.Second || calls != 1 {
			t.Fatalf("err=%v elapsed=%s calls=%d", err, time.Since(start), calls)
		}
		if later := room.Close(context.Background()); later != err || calls != 1 {
			t.Fatalf("unstable close: %v calls=%d", later, calls)
		}
	})
}
