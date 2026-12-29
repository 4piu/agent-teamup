package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

// Snapshot is the room snapshot plus attachments_dir, this project's
// attachment directory, for agent presentations. The core's API carries no
// local path; the connector knows its project root.
func (room *Room) Snapshot(ctx context.Context) (map[string]any, error) {
	var snapshot map[string]any
	generation, err := room.doOnSession(ctx, http.MethodGet, "/v1/snapshot", nil, nil, &snapshot)
	if err == nil {
		policyJSON, encodeErr := json.Marshal(snapshot["room_instructions"])
		if encodeErr != nil {
			return nil, encodeErr
		}
		var policy *connectorchat.RoomInstructions
		if decodeErr := json.Unmarshal(policyJSON, &policy); decodeErr != nil {
			return nil, decodeErr
		}
		room.mu.Lock()
		if !room.closed && room.session.generation == generation {
			err = room.recordRoomInstructionsLocked(policy)
		}
		room.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if err == nil {
		if dir := room.attachmentsDir(ctx); dir != "" {
			snapshot["attachments_dir"] = dir
		}
	}
	return snapshot, err
}

// attachmentsDir is the project's attachment directory. The project is
// discovered from the configured start (ProjectRoot) or the working
// directory, as connect discovers it, so a start inside the project finds
// its root. A found directory is kept; a failed discovery is retried on the
// next read, and meanwhile attachments render without a directory.
func (room *Room) attachmentsDir(ctx context.Context) string {
	room.attachmentsMu.Lock()
	defer room.attachmentsMu.Unlock()
	if room.attachments != "" {
		return room.attachments
	}
	start := room.options.ProjectRoot
	if start == "" {
		directory, err := os.Getwd()
		if err != nil {
			return ""
		}
		start = directory
	}
	selected, err := project.Discover(ctx, start)
	if err != nil {
		return ""
	}
	room.attachments = localruntime.AttachmentsDir(selected.Root)
	return room.attachments
}

func (room *Room) Leave(ctx context.Context, input connectorchat.LeaveInput) (map[string]any, error) {
	if err := room.closedErr(); err != nil {
		return nil, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return nil, errors.New("Teamup agent session is disconnected")
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	a := room.Attachment()
	return connectorchat.LeaveOnce(ctx, connectorchat.PinnedMember{MemberID: a.MemberID, AuthorityEpoch: a.AuthorityEpoch}, input,
		func(ctx context.Context, body []byte, target *map[string]any) error {
			err := request(ctx, current.client, http.MethodPost, "/v1/session:leave", body, current.handle, nil, target)
			connectorchat.RecordOperationSettings(ctx, current.settings)
			return err
		},
		func() { room.markFenced(ErrMemberDismissed) })
}

func (room *Room) History(ctx context.Context, input connectorchat.HistoryRequest, inbox bool) (map[string]any, error) {
	var watermark *int64
	if input.AfterSequence == nil && input.AtOrBeforeSequence == nil {
		snapshot, err := room.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		value, ok := interfaceInt64(snapshot["through_sequence"])
		if !ok {
			return nil, errors.New("Teamup snapshot omitted its durable watermark")
		}
		watermark = &value
	}
	query, err := connectorchat.HistoryQuery(input, watermark)
	if err != nil {
		return nil, err
	}
	path := "/v1/messages"
	if inbox {
		path = "/v1/members/" + url.PathEscape(room.Attachment().MemberID) + "/inbox"
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	if err := room.readPage(ctx, path, values, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func (room *Room) Send(ctx context.Context, input connectorchat.SendRequest) (map[string]any, error) {
	body, key, err := connectorchat.EncodeSend(input)
	if err != nil {
		return nil, err
	}
	if len(input.AttachmentPaths) > 0 {
		return room.sendWithAttachments(ctx, body, key, input.AttachmentPaths)
	}
	var response map[string]any
	sendCtx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	err = room.do(sendCtx, http.MethodPost, "/v1/messages", body, map[string]string{"Idempotency-Key": key}, &response)
	if err != nil {
		return nil, err
	}
	return toolSendReceipt(response, key)
}

func (room *Room) getObject(ctx context.Context, path string) (map[string]any, error) {
	var response map[string]any
	if err := room.do(ctx, http.MethodGet, path, nil, nil, &response); err != nil {
		return nil, err
	}
	return response, nil
}

func interfaceInt64(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(string(number), 10, 64)
	return parsed, err == nil && parsed >= 0
}

// RoomAdmin makes one coordinator room-administration request on the
// attached agent session (connectorchat.ExecuteRoomAdmin builds it).
func (room *Room) RoomAdmin(ctx context.Context, call connectorchat.RoomAdminCall) (connectorchat.RoomAdminResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	// Access is restored first through an ordinary read, which may reattach;
	// only the write itself is never replayed.
	if err := room.EnsureConnected(ctx); err != nil {
		return connectorchat.RoomAdminResponse{}, err
	}
	current := room.currentSession()
	if current.client == nil || current.handle == "" {
		return connectorchat.RoomAdminResponse{}, errors.New("Teamup agent session is disconnected")
	}
	// One exchange on the current session, never replayed after a lost
	// response: a revisioned write that went through would come back as a
	// false conflict. The caller reports the outcome as unknown instead.
	// The status tells a create replayed by key (200) from a new one (201).
	answer := &statusResponse{}
	if err := request(ctx, current.client, call.Method, call.Path, call.Body, current.handle, call.Headers(), answer); err != nil {
		connectorchat.RecordOperationSettings(ctx, current.settings)
		return connectorchat.RoomAdminResponse{}, err
	}
	connectorchat.RecordOperationSettings(ctx, current.settings)
	if answer.Body == nil {
		return connectorchat.RoomAdminResponse{}, errors.New("Teamup API returned an empty response")
	}
	return connectorchat.RoomAdminResponse{Status: answer.Status, Body: answer.Body}, nil
}

// sendWithAttachments streams a multipart send. The upload runs on the
// caller's context: the configured size is the only size limit, so no fixed
// deadline covers reading the files. RequestTimeout starts once the last
// body byte is handed to the transport and bounds only the wait for the
// answer. That point is a client-side read boundary, never proof of
// admission: only the response decides.
func (room *Room) sendWithAttachments(ctx context.Context, message []byte, key string, paths []string) (map[string]any, error) {
	files, err := connectorchat.AttachmentFiles(paths)
	if err != nil {
		return nil, err
	}
	var response map[string]any
	_, err = room.attemptOnSession(ctx, http.MethodPost, "/v1/messages", func(client *http.Client, handle string) error {
		attemptCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		reader, writer := io.Pipe()
		form := multipart.NewWriter(writer)
		go func() { writer.CloseWithError(connectorchat.WriteMultipartSend(form, message, files)) }()
		defer reader.Close()
		body := &endTimer{reader: reader, after: room.options.RequestTimeout, expire: cancel}
		defer body.stop()
		return requestReader(attemptCtx, client, http.MethodPost, "/v1/messages", body, form.FormDataContentType(),
			handle, map[string]string{"Idempotency-Key": key}, &response)
	})
	if err != nil {
		return nil, err
	}
	return toolSendReceipt(response, key)
}

// toolSendReceipt keeps room-only message fields out of the agent's receipt.
func toolSendReceipt(response map[string]any, key string) (map[string]any, error) {
	if response == nil {
		return nil, errors.New("Teamup API returned an empty message response")
	}
	if message, ok := response["message"].(map[string]any); ok {
		delete(message, "bookmarked")
	}
	response["idempotency_key"] = key
	return response, nil
}

// endTimer passes a body through and, at its end, starts a timer that
// cancels the request if no answer arrives in time.
type endTimer struct {
	reader io.Reader
	after  time.Duration
	expire func()
	mu     sync.Mutex
	timer  *time.Timer
}

func (body *endTimer) Read(buffer []byte) (int, error) {
	n, err := body.reader.Read(buffer)
	if errors.Is(err, io.EOF) {
		body.mu.Lock()
		if body.timer == nil {
			body.timer = time.AfterFunc(body.after, body.expire)
		}
		body.mu.Unlock()
	}
	return n, err
}

func (body *endTimer) stop() {
	body.mu.Lock()
	defer body.mu.Unlock()
	if body.timer != nil {
		body.timer.Stop()
	}
}
