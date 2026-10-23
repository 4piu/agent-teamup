//go:build acceptance

package at185

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Hold a real, fully received inbox response before the connector receives it.
// The proxy changes only timing. It does not seed a page or replace server data.
// This establishes the read snapshot before a later arrival, without claiming
// a scheduling barrier after the connector's final delivery-fence read.
func (r *room) holdFirstInboxResponse() (<-chan string, func(), *atomic.Int32) {
	r.t.Helper()
	_, socket := r.status()
	upstream := filepath.Join(r.root, "snapshot-upstream.sock")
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
	arrived := make(chan string, 1)
	released := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	reads := &atomic.Int32{}
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.Method != "GET" || !strings.HasSuffix(response.Request.URL.Path, "/inbox") {
			return nil
		}
		if reads.Add(1) != 1 {
			return nil
		}
		data, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
		if response.StatusCode != http.StatusOK {
			arrived <- fmt.Sprintf("unexpected inbox status %d: %s", response.StatusCode, data)
		} else {
			arrived <- string(data)
		}
		select {
		case <-released:
			return nil
		case <-response.Request.Context().Done():
			return response.Request.Context().Err()
		}
	}
	server := &http.Server{Handler: proxy}
	done := make(chan struct{})
	go func() { _ = server.Serve(listener); close(done) }()
	r.t.Cleanup(func() {
		release()
		_ = server.Close()
		<-done
		transport.CloseIdleConnections()
		if err := os.Rename(upstream, socket); err != nil {
			r.t.Errorf("restore snapshot proxy socket before shutdown: %v", err)
		}
	})
	return arrived, release, reads
}

func TestArrivalAfterReadSnapshotRemainsDiscoverable(t *testing.T) {
	r := newRoom(t)
	arrived, release, reads := r.holdFirstInboxResponse()
	h := r.join("18500014-0000-4000-8000-000000000014", true)
	const firstBody = "AT185_SNAPSHOT first complete task"
	first := r.send(h.member, firstBody, "urgent")
	select {
	case page := <-arrived:
		containsAll(t, page, first, firstBody)
		t.Log("real inbox response fully captured before later arrival")
	case <-time.After(10 * time.Second):
		t.Fatal("preparation did not reach the controlled real-response barrier")
	}
	const laterBody = "AT185_SNAPSHOT later arrival stays independent"
	later := r.send(h.member, laterBody, "low")
	release()
	wake := h.wake()
	containsAll(t, wake, first, firstBody)
	if strings.Contains(wake, later) || strings.Contains(wake, laterBody) {
		t.Fatalf("wake mixed an arrival after its one-read snapshot: %s", wake)
	}
	stillUnread(t, r, h, first, later)
	h.quiet()
	if n := reads.Load(); n != 1 {
		t.Fatalf("one preparation performed %d inbox requests", n)
	}
	h.ack(first)
	const triggerBody = "AT185_SNAPSHOT later discovery trigger"
	trigger := r.send(h.member, triggerBody, "urgent")
	containsAll(t, h.wake(), later, laterBody, trigger, triggerBody)
	stillUnread(t, r, h, later, trigger)
	h.ack(later, trigger)
}
