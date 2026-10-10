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

func TestOversizedOrInvalidResponsesAreDefiniteFailures(t *testing.T) {
	for name, test := range map[string]struct {
		body string
		want error
	}{
		"oversized":      {body: `{"padding":"` + strings.Repeat("x", maximumResponseBody) + `"}`, want: errResponseTooLarge},
		"malformed":      {body: `{"cohorts":`, want: errResponseInvalid},
		"trailing":       {body: `{} {}`, want: errResponseInvalid},
		"exactly at cap": {body: `{"padding":"` + strings.Repeat("x", maximumResponseBody-14) + `"}`},
	} {
		t.Run(name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return responseWith(http.StatusOK, test.body), nil
			})}
			var target map[string]any
			err := request(context.Background(), client, http.MethodGet, "/v1/snapshot", nil, "", nil, &target)
			if test.want == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, test.want) || reconnectable(err) {
				t.Fatalf("error = %v (reconnectable %t), want definite %v", err, reconnectable(err), test.want)
			}
		})
	}
}
