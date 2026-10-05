// Package localapi provides authenticated local HTTP transport and request
// construction. Callers own API schemas, response handling and timeouts.
package localapi

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
)

// NewHTTPClient verifies the Unix socket peer before sending HTTP bytes.
// The caller supplies request deadlines; no client-wide timeout is imposed.
func NewHTTPClient(socketPath string) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialVerifiedCore(ctx, socketPath)
		},
	}
	return &http.Client{Transport: transport}
}

// NewRequest preserves the supplied context and adds session authentication.
// Additional headers are applied after the defaults, including JSON content
// type for a non-nil body. Paths may include query parameters.
func NewRequest(ctx context.Context, sessionHandle, method, path string, body []byte, headers map[string]string) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "TeamupSession "+sessionHandle)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	return request, nil
}
