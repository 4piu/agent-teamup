package codex

import (
	"bufio"
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestReviewStatusFirstUseAttachmentHonorsCallBound(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "overall40s"
		if early {
			name = "caller1s"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				caller := context.Background()
				limit := 40 * time.Second
				if early {
					var cancel context.CancelFunc
					caller, cancel = context.WithTimeout(caller, time.Second)
					defer cancel()
					limit = time.Second
				}
				c := newConnector(context.Background(), func(ctx context.Context, _ string) (Room, error) {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(45 * time.Second):
						t.Logf("factory context after45s: %v", ctx.Err())
						return newRouterTestRoom(testThreadID), nil
					}
				})
				defer c.Close(context.Background())
				start := time.Now()
				result, _, err := c.status(caller, routerRequest(testThreadID), statusInput{})
				t.Logf("first-use elapsed=%s result=%+v err=%v", time.Since(start), result, err)
				if elapsed := time.Since(start); elapsed > limit {
					t.Errorf("first-use status took %s, limit %s", elapsed, limit)
				}
			})
		})
	}
}
func TestReviewStatusRouterSetupControl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newBYOCRouter(context.Background(), nil, func(setup context.Context, _ context.Context, _ string) (pushRoom, error) {
			<-setup.Done()
			return nil, setup.Err()
		}, nil)
		routerTestCleanup(t, r)
		start := time.Now()
		result, _, err := r.status(context.Background(), routerRequest(testThreadID), statusInput{})
		t.Logf("router setup elapsed=%s result=%+v err=%v", time.Since(start), result, err)
		if elapsed := time.Since(start); elapsed > 40*time.Second {
			t.Fatalf("router setup exceeded40s: %s", elapsed)
		}
	})
}

var _ = connectorchat.StatusUnreachable

type reviewProjectRoom struct {
	*routerTestRoom
	client *http.Client
}

func (r reviewProjectRoom) ensureConnected(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://room/v1/project", nil)
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err
}
func TestReviewStatusProjectBodySharesReadBudget(t *testing.T) {
	for _, person := range []bool{false, true} {
		name := "managed"
		if person {
			name = "person"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, b := net.Pipe()
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer b.Close()
					req, err := http.ReadRequest(bufio.NewReader(b))
					if err != nil {
						return
					}
					req.Body.Close()
					io.WriteString(b, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n")
					io.Copy(io.Discard, b)
				}()
				tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return a, nil }}
				defer tr.CloseIdleConnections()
				r := reviewProjectRoom{newRouterTestRoom(testThreadID), &http.Client{Transport: tr}}
				start := time.Now()
				if person {
					router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return r, nil }, nil)
					routerTestCleanup(t, router)
					result, _, err := router.status(context.Background(), routerRequest(testThreadID), statusInput{})
					t.Logf("project body elapsed=%s result=%+v err=%v", time.Since(start), result, err)
				} else {
					c := newConnector(context.Background(), func(context.Context, string) (Room, error) { return r, nil })
					defer c.Close(context.Background())
					result, _, err := c.status(context.Background(), routerRequest(testThreadID), statusInput{})
					t.Logf("project body elapsed=%s result=%+v err=%v", time.Since(start), result, err)
				}
				if elapsed := time.Since(start); elapsed > 10*time.Second {
					t.Errorf("project body consumed %s, want at most shared10s read budget", elapsed)
				}
				<-done
			})
		})
	}
}

// A status must be able to leave a binding wait without disturbing its owner.
func TestStatusBindingMutexHonorsCallerDeadline(t *testing.T) {
	{
		c := newConnector(context.Background(), func(context.Context, string) (Room, error) { return newRouterTestRoom(testThreadID), nil })
		defer c.Close(context.Background())
		c.mu.Lock()
		go func() { time.Sleep(time.Second); c.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, _, statusErr := c.status(ctx, routerRequest(testThreadID), statusInput{})
		if time.Since(start) > 500*time.Millisecond || statusErr == nil {
			t.Fatalf("binding wait took %s, err=%v", time.Since(start), statusErr)
		}
	}
}

type statusWaitingRoom struct{ *routerTestRoom }

func (r statusWaitingRoom) WaitConnected(ctx context.Context) error {
	select {
	case <-time.After(20 * time.Second):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (r statusWaitingRoom) ensureConnected(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (r statusWaitingRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	return nil, ctx.Err()
}

func TestStatusConnectionWaitPrecedesProjectReadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := statusWaitingRoom{newRouterTestRoom(testThreadID)}
		c := newConnector(context.Background(), func(context.Context, string) (Room, error) { return r, nil })
		defer c.Close(context.Background())
		start := time.Now()
		result, _, statusErr := c.status(context.Background(), routerRequest(testThreadID), statusInput{})
		if time.Since(start) != 30*time.Second || statusErr != nil || result == nil || !result.IsError {
			t.Fatalf("elapsed=%s result=%+v error=%v", time.Since(start), result, statusErr)
		}
	})
}
