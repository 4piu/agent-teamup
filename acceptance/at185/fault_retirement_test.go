//go:build acceptance

package at185

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// interceptInbox preserves the real server/store and native connector. A Unix
// proxy injects one 503 only at the recipient inbox-read boundary, then forwards
// every request. Restore the original socket before room shutdown cleanup.
func (r *room) interceptInbox() *atomic.Int32 {
	r.t.Helper()
	_, socket := r.status()
	upstream := filepath.Join(r.root, "upstream.sock")
	if err := os.Rename(socket, upstream); err != nil {
		r.t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.Rename(upstream, socket)
		r.t.Fatal(err)
	}
	if err := os.Chmod(socket, 0600); err != nil {
		_ = listener.Close()
		_ = os.Rename(upstream, socket)
		r.t.Fatal(err)
	}
	target, _ := url.Parse("http://teamup.local")
	proxy := httputil.NewSingleHostReverseProxy(target)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", upstream)
	}}
	proxy.Transport = transport
	reads := &atomic.Int32{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == "GET" && strings.HasSuffix(req.URL.Path, "/inbox") {
			if reads.Add(1) == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintln(w, `{"error":{"code":"temporarily_unavailable","message":"controlled AT185 read refusal"}}`)
				return
			}
		}
		proxy.ServeHTTP(w, req)
	})}
	done := make(chan struct{})
	go func() { _ = server.Serve(listener); close(done) }()
	r.t.Cleanup(func() {
		_ = server.Close()
		<-done
		transport.CloseIdleConnections()
		// UnixListener.Close removes only the proxy's own socket path.
		if err := os.Rename(upstream, socket); err != nil {
			r.t.Errorf("restore scratch server socket before shutdown: %v", err)
		}
	})
	return reads
}

func TestFailedContentReadFallsBackWithoutConsumingMailOrStartingLoop(t *testing.T) {
	r := newRoom(t)
	reads := r.interceptInbox()
	h := r.join("18500009-0000-4000-8000-000000000009", true)
	const failedBody = "AT185_READ_REFUSED_BODY"
	first := r.send(h.member, failedBody, "urgent")
	hintOnly(t, h.wake(), failedBody)
	if n := reads.Load(); n != 1 {
		t.Fatalf("fault fixture did not observe one content fetch: %d", n)
	}
	stillUnread(t, r, h, first)
	h.quiet()
	if n := reads.Load(); n != 1 {
		t.Fatalf("content failure caused an extra background read: %d", n)
	}
	const laterBody = "AT185_READ_RECOVERY_BODY"
	later := r.send(h.member, laterBody, "urgent")
	containsAll(t, h.wake(), first, failedBody, later, laterBody)
	stillUnread(t, r, h, first, later)
	h.ack(first, later)
}

func TestRetiredNativeSessionReceivesNoNewWakeAndMailRemainsDiscoverable(t *testing.T) {
	r := newRoom(t)
	const subject = "18500010-0000-4000-8000-000000000010"
	h := r.join(subject, true)
	handle := r.operator()
	path := "/v1/members/" + h.member
	member := r.api("GET", path, nil, handle)
	r.api("POST", path+":detach-current-session", map[string]any{"expected_revision": member["revision"]}, handle)
	id := r.send(h.member, "AT185 after native session retirement", "urgent")
	h.quiet()
	stillUnread(t, r, h, id)
	_ = h.session.Close()
	_ = h.listener.Close()
	// A fresh controlled native process may reattach the same enrolled subject;
	// discoverability is asserted via an explicit inbox read, without promising
	// that best-effort native delivery must replay the covered old wake.
	resumed := r.join(subject, true)
	if resumed.member != h.member {
		t.Fatalf("native restart changed member: %s -> %s", h.member, resumed.member)
	}
	containsAll(t, resumed.inbox(), id, "AT185 after native session retirement")
	resumed.ack(id)
	if state := r.state(id, resumed.member); state.State != "acknowledged" {
		t.Fatalf("reattached acknowledgement failed: %+v", state)
	}
}
