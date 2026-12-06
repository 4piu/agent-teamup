package localapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRequestPreservesBodyHeadersURLAndContext(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	defer cancel()
	for _, test := range []struct {
		name string
		body []byte
	}{
		{"nil", nil}, {"empty", []byte{}}, {"bytes", []byte("{\"text\":\"a\\nb\"}\n")},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := NewRequest(ctx, "opaque", http.MethodPost, "/v1/messages/a%2Fb?after=3&name=a%20b", test.body, map[string]string{"Idempotency-Key": "request-1"})
			if err != nil {
				t.Fatal(err)
			}
			if request.Context() != ctx || request.Method != http.MethodPost || request.URL.String() != "http://teamup.local/v1/messages/a%2Fb?after=3&name=a%20b" {
				t.Fatalf("request context/method/URL changed: %v", request)
			}
			if request.Header.Get("Authorization") != "TeamupSession opaque" || request.Header.Get("Idempotency-Key") != "request-1" {
				t.Fatalf("headers = %v", request.Header)
			}
			if test.body == nil {
				if request.Body != nil || request.Header.Get("Content-Type") != "" {
					t.Fatal("nil body acquired a reader or content type")
				}
			} else {
				data, err := io.ReadAll(request.Body)
				if err != nil || !bytes.Equal(data, test.body) || request.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("body=%q content type=%q error=%v", data, request.Header.Get("Content-Type"), err)
				}
			}
		})
	}
	request, err := NewRequest(ctx, "opaque", http.MethodGet, "/v1/events", []byte("{}"), map[string]string{
		"Accept": "text/event-stream", "Authorization": "override", "Content-Type": "custom/type",
	})
	if err != nil || request.Header.Get("Authorization") != "override" || request.Header.Get("Content-Type") != "custom/type" || request.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("additional headers not applied last: %v, %v", request, err)
	}
	cancel()
	if !errors.Is(request.Context().Err(), context.Canceled) {
		t.Fatal("caller cancellation was lost")
	}
	if _, err := NewRequest(ctx, "opaque", http.MethodGet, "/bad%escape", nil, nil); err == nil {
		t.Fatal("invalid request URL accepted")
	}
}

func TestHTTPClientKeepsTimeoutPolicyWithCaller(t *testing.T) {
	client := NewHTTPClient("unused.sock")
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || !transport.DisableKeepAlives || transport.DialContext == nil || client.Timeout != 0 {
		t.Fatalf("transport or timeout policy changed: %#v", client)
	}
}

func TestProductionDependencies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect production dependencies: %v\n%s", err, data)
	}
	allowed := []string{"github.com/4piu/agent-teamup/localapi"}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		allowed = append(allowed,
			"github.com/4piu/agent-teamup/internal/identity",
			"github.com/4piu/agent-teamup/internal/localruntime",
			"github.com/4piu/agent-teamup/internal/project",
		)
	}
	switch runtime.GOOS {
	case "darwin":
		allowed = append(allowed, "golang.org/x/sys/unix")
	case "windows":
		allowed = append(allowed, "golang.org/x/sys/windows")
	}
	got := strings.Fields(string(data))
	slices.Sort(got)
	slices.Sort(allowed)
	if !slices.Equal(got, allowed) {
		t.Fatalf("production dependencies = %v, want %v", got, allowed)
	}
}
