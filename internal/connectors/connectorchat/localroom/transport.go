package localroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

type apiError struct {
	status  int
	code    string
	message string
}

// APIErrorCode exposes a definite server response without converting transport
// loss into proof that no effect occurred.
func APIErrorCode(err error) string {
	var failure *apiError
	if errors.As(err, &failure) {
		return failure.code
	}
	return ""
}

func (failure *apiError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d (%s): %s", failure.status, failure.code, failure.message)
}

func (failure *apiError) APIErrorCode() string { return failure.code }

func request(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, headers map[string]string, target any) error {
	httpRequest, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		httpRequest.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		httpRequest.Header.Set("Authorization", "TeamupSession "+handle)
	}
	for name, value := range headers {
		httpRequest.Header.Set(name, value)
	}
	response, err := client.Do(httpRequest)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return &apiError{status: response.StatusCode, code: envelope.Error.Code, message: envelope.Error.Message}
	}
	if target == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err = decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("Teamup API returned trailing JSON data")
	}
	return nil
}

// Terminal attachment outcomes. They are final for one Room: recovery is a
// new explicit join and a new Room, never a reconnect loop.
var (
	ErrNotEnrolled     = errors.New("this conversation has not joined the Teamup room")
	ErrMemberDismissed = errors.New("this conversation's Teamup member is dismissed")
	ErrManagedOwned    = errors.New("this conversation's Teamup member is under managed control")
)

// terminalCause maps a definite server refusal to its typed terminal outcome.
func terminalCause(err error) error {
	var failure *apiError
	if !errors.As(err, &failure) || failure.status != http.StatusConflict {
		return nil
	}
	switch failure.code {
	case "not_enrolled":
		return ErrNotEnrolled
	case "member_dismissed":
		return ErrMemberDismissed
	case "managed_owned":
		return ErrManagedOwned
	}
	return nil
}

func isUnauthorized(err error) bool {
	var failure *apiError
	return errors.As(err, &failure) && failure.status == http.StatusUnauthorized
}

func reconnectable(err error) bool {
	if errors.Is(err, errClosed) || errors.Is(err, ErrNotEnrolled) || errors.Is(err, ErrMemberDismissed) || errors.Is(err, ErrManagedOwned) {
		return false
	}
	var failure *apiError
	if !errors.As(err, &failure) {
		return true
	}
	return failure.status == http.StatusUnauthorized || failure.status == http.StatusServiceUnavailable
}
