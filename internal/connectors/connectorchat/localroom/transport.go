package localroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"io"
	"net/http"
	"strings"
)

// A response the server did send, but which is oversized or not valid JSON,
// is a non-reconnectable response error: reattaching would only fetch it
// again. It is not proof that a write failed to commit; a POST whose response
// is unusable may still have taken effect, so it never counts as a receipt.
const maximumResponseBody = 24 << 20

var (
	errResponseTooLarge = errors.New("Teamup API response exceeds 24 MiB")
	errResponseInvalid  = errors.New("Teamup API returned invalid JSON")
)

// invalidResponse keeps the frozen refusal text while marking unusable
// server state as terminal for the connection actor.
type invalidResponse string

func (failure invalidResponse) Error() string { return string(failure) }
func (failure invalidResponse) Unwrap() error { return errResponseInvalid }

// transportError keeps a failed exchange's cause (a local socket path, for
// example) out of the message a model may read; errors.Is still sees it.
type transportError struct{ cause error }

func (failure *transportError) Error() string { return "Teamup API transport failed" }
func (failure *transportError) Unwrap() error { return failure.cause }

// statusResponse is a decode target that also keeps the success status.
type statusResponse struct {
	Status int
	Body   map[string]any
}

// rawResponse preserves opaque response bytes and revision headers, including
// no-content successes and conflicts. It is not a JSON decoding target.
type rawResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

type apiError struct {
	status  int
	code    string
	message string
}

// APIErrorCode exposes a definite server response without converting transport
// loss into proof that no effect occurred.
func APIErrorCode(err error) string {
	var failure interface{ APIErrorCode() string }
	if errors.As(err, &failure) {
		return failure.APIErrorCode()
	}
	return ""
}

func (failure *apiError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d (%s): %s", failure.status, failure.code, failure.message)
}

func (failure *apiError) APIErrorCode() string { return failure.code }
func (failure *apiError) APIErrorStatus() int  { return failure.status }

func request(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, headers map[string]string, target any) error {
	contentType := ""
	if body != nil {
		contentType = "application/json"
	}
	return requestReader(ctx, client, method, path, bytes.NewReader(body), contentType, handle, headers, target)
}

// requestReader is request with a streamed body of the given content type.
func requestReader(ctx context.Context, client *http.Client, method, path string, body io.Reader, contentType, handle string, headers map[string]string, target any) error {
	httpRequest, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, body)
	if err != nil {
		return err
	}
	if contentType != "" {
		httpRequest.Header.Set("Content-Type", contentType)
	}
	if handle != "" {
		httpRequest.Header.Set("Authorization", "TeamupSession "+handle)
	}
	// The intent travels with the context: background work is passive.
	httpRequest.Header.Set(connectorchat.IntentHeader, connectorchat.IntentOf(ctx))
	for name, value := range headers {
		httpRequest.Header.Set(name, value)
	}
	response, err := client.Do(httpRequest)
	if err != nil {
		return &transportError{cause: err}
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumResponseBody+1))
	if err != nil {
		return &transportError{cause: err}
	}
	if len(data) > maximumResponseBody {
		return errResponseTooLarge
	}
	if raw, ok := target.(*rawResponse); ok {
		raw.Status = response.StatusCode
		raw.Headers = response.Header.Clone()
		raw.Body = append([]byte(nil), data...)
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
	if _, ok := target.(*rawResponse); ok {
		return nil
	}
	if answer, ok := target.(*statusResponse); ok {
		answer.Status = response.StatusCode
		target = &answer.Body
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err = decoder.Decode(target); err != nil {
		return fmt.Errorf("%w: %v", errResponseInvalid, err)
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data", errResponseInvalid)
	}
	return nil
}

// Terminal attachment outcomes. They are final for one Room: recovery is a
// new explicit join and a new Room, never a reconnect loop.
var (
	ErrNotEnrolled           = errors.New("this conversation has not joined the Teamup room")
	ErrMemberDismissed error = &terminalCodeError{code: "not_a_member", message: "this conversation's Teamup member is dismissed"}
	ErrManagedOwned          = errors.New("this conversation's Teamup member is under managed control")
	ErrReplaced        error = &terminalCodeError{code: "replaced", message: "Another connection took over this member."}
	ErrTeamupUpdated         = errors.New("Teamup was updated. Restart this app to reconnect.")
	// ErrRoomNeedsUpdate matches the local refusal of a room below this
	// client's own minimum (connectorprotocol.CheckRoom).
	ErrRoomNeedsUpdate error = &connectorprotocol.RoomTooOldError{}
)

// A terminal connection outcome keeps its canonical room code when carried
// through a fence or wrapped by Run, including when it arrived on the stream.
type terminalCodeError struct{ code, message string }

func (failure *terminalCodeError) Error() string        { return failure.message }
func (failure *terminalCodeError) APIErrorCode() string { return failure.code }

// AttachmentTerminalCause shares definite bootstrap refusal classification
// with adapter-owned room engines. Only a structured HTTP 409 is authority;
// transport failures and error text never become terminal outcomes.
func AttachmentTerminalCause(err error) error {
	var tooOld *connectorprotocol.RoomTooOldError
	if errors.As(err, &tooOld) {
		return tooOld
	}
	var failure interface {
		APIErrorStatus() int
		APIErrorCode() string
	}
	if !errors.As(err, &failure) || failure.APIErrorStatus() != http.StatusConflict {
		return nil
	}
	switch failure.APIErrorCode() {
	case "not_enrolled":
		return ErrNotEnrolled
	case "member_dismissed":
		return ErrMemberDismissed
	case "not_a_member":
		return ErrMemberDismissed
	case "managed_owned":
		return ErrManagedOwned
	case "replaced":
		return ErrReplaced
	case "teamup_updated":
		return ErrTeamupUpdated
	}
	return nil
}

// RemovedFromRoom reports whether a bootstrap refusal says the agent's member
// was removed from the room: the room answers a removed agent with 403
// "forbidden" and a fixed text, not a 409 (connectorprotocol.RemovedAgentMessage).
func RemovedFromRoom(err error) bool {
	var failure interface {
		APIErrorStatus() int
		APIErrorCode() string
	}
	return errors.As(err, &failure) && failure.APIErrorStatus() == http.StatusForbidden && failure.APIErrorCode() == "forbidden" &&
		strings.Contains(err.Error(), connectorprotocol.RemovedAgentMessage)
}

func terminalCause(err error) error { return AttachmentTerminalCause(err) }

func isUnauthorized(err error) bool {
	var failure *apiError
	return errors.As(err, &failure) && failure.status == http.StatusUnauthorized
}

// reconnectable classifies definite responses on any request. Transport
// failures reconnect only when the connection actor or heartbeat owns them.
func reconnectable(err error) bool {
	if err == nil || errors.Is(err, errClosed) || errors.Is(err, ErrNotEnrolled) || errors.Is(err, ErrMemberDismissed) || errors.Is(err, ErrManagedOwned) || errors.Is(err, ErrReplaced) || errors.Is(err, ErrTeamupUpdated) || errors.Is(err, ErrRoomNeedsUpdate) {
		return false
	}
	var failure *apiError
	return errors.As(err, &failure) && (failure.status == http.StatusUnauthorized || failure.code == "session_unknown")
}

func serverStopping(err error) bool {
	var failure *apiError
	return errors.As(err, &failure) && failure.status == http.StatusServiceUnavailable && failure.code == "server_stopping"
}
