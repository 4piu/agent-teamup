package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// SSE support is below so finite command code remains a conventional request/
// response client and watch is the only long-lived path.
type sseEvent struct {
	ID    string
	Event string
	Data  json.RawMessage
}

func runChatWatch(ctx context.Context, options chatOptions, stdout io.Writer) error {
	cursor := one(options, "after")
	// Watching only reads: it never starts the server or counts as use. With
	// no server running it waits for one, as it does after a disconnect.
	client, session, err := bootstrapChatClient(ctx, true, probeChatClient)
	if errors.Is(err, runtimecore.ErrNotRunning) {
		_, _ = fmt.Fprintln(os.Stderr, "teamup: the project server is not running; waiting for it to start")
		var replacement *chatSession
		client, replacement, err = reconnectWatch(ctx, true, probeChatClient)
		if err == nil {
			session = *replacement
		}
	}
	if err != nil {
		return err
	}
	defer func() {
		if client == nil {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
		defer cancel()
		_ = client.closeSession(closeCtx, session)
		client.close()
	}()
	if cursor == "" {
		snapshot, snapshotErr := client.getObject(ctx, "/v1/snapshot", session.Handle)
		if snapshotErr != nil {
			return snapshotErr
		}
		watermark, ok := numberInt64(snapshot["through_sequence"])
		if !ok {
			return errors.New("local API snapshot omitted its durable watermark")
		}
		cursor = strconv.FormatInt(watermark, 10)
		// Snapshot authentication renewed the lease. Obtain its authoritative
		// deadline through the public heartbeat response before scheduling the
		// watch timer; SSE traffic itself never renews.
		expires, heartbeatErr := client.heartbeat(ctx, session.Handle)
		if heartbeatErr != nil {
			return heartbeatErr
		}
		session.ExpiresAt = expires
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err = watchConnection(ctx, client, &session, &cursor, options.json, stdout)
		if errors.Is(err, context.Canceled) {
			return err
		}
		if errors.Is(err, errWatchOutput) {
			return err
		}
		unauthenticated := false
		var apiErr *cliAPIError
		if errors.As(err, &apiErr) {
			if apiErr.Status != http.StatusUnauthorized {
				return err
			}
			unauthenticated = true
		}
		client.close()
		if !waitWatchRetry(ctx) {
			return ctx.Err()
		}
		var replacement *chatSession
		client, replacement, err = reconnectWatch(ctx, unauthenticated, probeChatClient)
		if err != nil {
			return err
		}
		if replacement != nil {
			session = *replacement
		}
	}
}

// reconnectWatch is the watch's passive reconnect: it waits for a running
// server and never starts one. When the old session was rejected it also
// bootstraps a fresh one, passively. While the server is definitely absent
// (ErrNotRunning) it keeps waiting. An ambiguous bootstrap failure is
// returned, never replayed.
func reconnectWatch(ctx context.Context, unauthenticated bool, acquire func(context.Context) (*chatAPIClient, error)) (*chatAPIClient, *chatSession, error) {
	for {
		if unauthenticated {
			client, session, err := bootstrapChatClient(ctx, true, acquire)
			if err == nil {
				return client, &session, nil
			}
			if !errors.Is(err, runtimecore.ErrNotRunning) {
				return nil, nil, err
			}
		} else if client, err := acquire(ctx); err == nil {
			return client, nil, nil
		}
		if !waitWatchRetry(ctx) {
			return nil, nil, ctx.Err()
		}
	}
}

func watchConnection(ctx context.Context, client *chatAPIClient, session *chatSession, cursor *string, jsonOutput bool, stdout io.Writer) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://teamup.local/v1/events", nil)
	if err != nil {
		return errors.New("could not create the event request")
	}
	request.Header.Set("Authorization", chatAuthorizationScheme+" "+session.Handle)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set(chatIntentHeader, chatIntentPassive)
	request.Header.Set("Last-Event-ID", *cursor)
	response, err := client.http.Do(request)
	if err != nil {
		return errors.New("local event transport failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		return decodeCLIAPIError(response.StatusCode, data)
	}
	events := make(chan sseEvent)
	readResult := make(chan error, 1)
	readContext, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	go func() { readResult <- readSSE(readContext, response.Body, events) }()
	heartbeat := time.NewTimer(heartbeatDelay(session.ExpiresAt))
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			response.Body.Close()
			return ctx.Err()
		case err := <-readResult:
			return err
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if event.ID != "" && (event.Event == "durable.event" || event.Event == "durable.cursor") {
				*cursor = event.ID
			}
			if !watchShowsEvent(event) {
				continue
			}
			if err := writeWatchEvent(stdout, event, jsonOutput); err != nil {
				return errWatchOutput
			}
		case <-heartbeat.C:
			expires, heartbeatErr := client.heartbeat(ctx, session.Handle)
			if heartbeatErr != nil {
				return heartbeatErr
			}
			session.ExpiresAt = expires
			heartbeat.Reset(heartbeatDelay(expires))
		}
	}
}

// watchShowsEvent omits the live mailbox.wake frame. It is a hint for a
// connector, names a server session, and adds nothing the durable
// message.accepted event has not shown. Every other event is printed as is.
func watchShowsEvent(event sseEvent) bool { return event.Event != "mailbox.wake" }

func readSSE(ctx context.Context, reader io.Reader, output chan<- sseEvent) error {
	defer close(output)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 25<<20)
	event := sseEvent{}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if event.Event != "" && len(event.Data) != 0 {
				select {
				case output <- event:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			event = sseEvent{}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "id":
			event.ID = value
		case "event":
			event.Event = value
		case "data":
			if len(event.Data) != 0 {
				event.Data = append(event.Data, '\n')
			}
			event.Data = append(event.Data, value...)
		}
	}
	if err := scanner.Err(); err != nil {
		return errors.New("local event stream failed")
	}
	return io.EOF
}

func writeWatchEvent(writer io.Writer, event sseEvent, jsonOutput bool) error {
	if !json.Valid(event.Data) {
		return errors.New("local event stream returned invalid JSON")
	}
	if jsonOutput {
		value := struct {
			Event string          `json:"event"`
			ID    string          `json:"id,omitempty"`
			Data  json.RawMessage `json:"data"`
		}{Event: event.Event, ID: event.ID, Data: event.Data}
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	if event.ID != "" {
		_, err := fmt.Fprintf(writer, "%s %s %s\n", event.ID, event.Event, event.Data)
		return err
	}
	_, err := fmt.Fprintf(writer, "%s %s\n", event.Event, event.Data)
	return err
}

func waitWatchRetry(ctx context.Context) bool {
	timer := time.NewTimer(watchReconnectDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
