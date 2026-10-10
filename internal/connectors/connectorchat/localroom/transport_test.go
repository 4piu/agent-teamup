package localroom

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestTransportErrorDoesNotExposePrivateCause(t *testing.T) {
	cause := errors.New("dial unix /private/project/socket: refused")
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, cause })}
	err := request(context.Background(), client, http.MethodGet, "/v1/snapshot", nil, "", nil, nil)
	if err == nil || strings.Contains(err.Error(), "/private/project") || err.Error() != "Teamup API transport failed" {
		t.Fatalf("transport error = %v", err)
	}
	if !errors.Is(err, cause) || !reconnectable(err) {
		t.Fatal("transport error lost its cause or its retry classification")
	}
}
