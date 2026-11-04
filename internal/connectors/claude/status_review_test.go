package claude

import (
	"bufio"
	"context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

// EnsureConnected in production first waits for connection, then GETs /v1/project.
// This room is already connected, so its project HTTP body must share the 10s reads budget.
type reviewProjectRoom struct {
	*fakeRoom
	client *http.Client
}

func (r reviewProjectRoom) EnsureConnected(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://room/v1/project", nil)
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err
}
func (r reviewProjectRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.fakeRoom.Snapshot(ctx)
}
func TestReviewStatusProjectBodySharesReadBudget(t *testing.T) {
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
		r := reviewProjectRoom{byocRoom(), &http.Client{Transport: tr}}
		c, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return r, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(context.Background())
		start := time.Now()
		result, _, err := c.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
		t.Logf("connected project body elapsed=%s result=%+v error=%v", time.Since(start), result, err)
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("project body consumed %s, want at most shared 10s read budget", elapsed)
		}
		if err != nil || result == nil || !result.IsError {
			t.Errorf("expiry did not answer tool error: %+v %v", result, err)
		}
		<-done
	})
}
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
				c, err := NewBYOCConnector(context.Background(), testSessionID, func(ctx context.Context, _ string) (Room, error) {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(45 * time.Second):
						t.Logf("factory context after45s: %v", ctx.Err())
						return byocRoom(), nil
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close(context.Background())
				start := time.Now()
				result, _, err := c.status(caller, &mcp.CallToolRequest{}, statusInput{})
				t.Logf("first-use elapsed=%s result=%+v err=%v", time.Since(start), result, err)
				if elapsed := time.Since(start); elapsed > limit {
					t.Errorf("first-use status took %s, limit %s", elapsed, limit)
				}
			})
		})
	}
}

// Control: the same already-attached Room recovers without replacement.
type reviewRecoveringRoom struct {
	*fakeRoom
	broken bool
}

func (r *reviewRecoveringRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	if r.broken {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.fakeRoom.Snapshot(ctx)
}
func TestReviewStatusRecoveryKeepsSameAttachment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &reviewRecoveringRoom{byocRoom(), true}
		builds := 0
		var factoryCtx context.Context
		c, err := NewBYOCConnector(context.Background(), testSessionID, func(ctx context.Context, _ string) (Room, error) { factoryCtx = ctx; builds++; return r, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(context.Background())
		first, _, err := c.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
		if err != nil || first == nil || !first.IsError {
			t.Fatalf("first=%+v %v", first, err)
		}
		if factoryCtx.Err() != nil {
			t.Fatalf("expired status cancelled established room: %v", factoryCtx.Err())
		}
		r.broken = false
		second, _, err := c.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
		if err != nil || second == nil || second.IsError {
			t.Fatalf("second=%+v %v", second, err)
		}
		if builds != 1 || c.room != r || r.closed != 0 {
			t.Fatalf("attachment changed: builds=%d closed=%d", builds, r.closed)
		}
	})
}

// A status must be able to leave a binding wait without disturbing its owner.
func TestStatusBindingMutexHonorsCallerDeadline(t *testing.T) {
	{
		c, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return byocRoom(), nil })
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(context.Background())
		c.mu.Lock()
		go func() { time.Sleep(time.Second); c.mu.Unlock() }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, _, statusErr := c.status(ctx, &mcp.CallToolRequest{}, statusInput{})
		if time.Since(start) > 500*time.Millisecond || statusErr == nil {
			t.Fatalf("binding wait took %s, err=%v", time.Since(start), statusErr)
		}
	}
}

type statusWaitingRoom struct{ *fakeRoom }

func (r statusWaitingRoom) WaitConnected(ctx context.Context) error {
	select {
	case <-time.After(20 * time.Second):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (r statusWaitingRoom) EnsureConnected(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (r statusWaitingRoom) Snapshot(ctx context.Context) (map[string]any, error) {
	return nil, ctx.Err()
}

func TestStatusConnectionWaitPrecedesProjectReadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := statusWaitingRoom{byocRoom()}
		c, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return r, nil })
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(context.Background())
		start := time.Now()
		result, _, statusErr := c.status(context.Background(), &mcp.CallToolRequest{}, statusInput{})
		if time.Since(start) != 30*time.Second || statusErr != nil || result == nil || !result.IsError {
			t.Fatalf("elapsed=%s result=%+v error=%v", time.Since(start), result, statusErr)
		}
	})
}
