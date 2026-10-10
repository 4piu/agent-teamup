package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

const (
	chatAuthorizationScheme = "TeamupSession"
	chatRequestTimeout      = 10 * time.Second
	chatBootstrapTimeout    = 20 * time.Second
	chatBootstrapRetryDelay = 20 * time.Millisecond
	watchReconnectDelay     = 100 * time.Millisecond
	minimumHeartbeatDelay   = 10 * time.Millisecond
	maxCLITextBytes         = 64 << 10
)

type chatOptions struct {
	command string
	json    bool
	values  map[string][]string
	args    []string
}

type chatAPIClient struct {
	http        *http.Client
	sendTimeout time.Duration
	// intent is sent as Teamup-Intent on every request: use for a human's
	// command that changes the room, passive for reads, status reports and
	// every watch connection.
	intent string
}

// The intent header; these literals mirror internal/activity.
const (
	chatIntentHeader  = "Teamup-Intent"
	chatIntentUse     = "use"
	chatIntentPassive = "passive"
)

type chatSession struct {
	Handle    string
	MemberID  string
	ExpiresAt time.Time
}

type cliAPIError struct {
	Status  int
	Code    string
	Message string
}

var errLocalAPITransport = errors.New("local API transport failed")
var errWatchOutput = errors.New("could not write watch output")

func (err *cliAPIError) Error() string {
	if err.Message != "" {
		return err.Message
	}
	return fmt.Sprintf("local API returned HTTP %d", err.Status)
}

func runChat(args []string, _ Environment, stdin io.Reader, stdout, stderr io.Writer) int {
	options, err := parseChat(args)
	if err != nil {
		return chatUsageError(stderr, hasJSONFlag(args), err.Error())
	}
	if !interactiveInput(stdin) || options.json {
		if err := requireChatInputs(options); err != nil {
			return chatUsageError(stderr, options.json, err.Error())
		}
	}
	if options.command == "watch" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runChatWatch(ctx, options, stdout); err != nil {
			if errors.Is(err, context.Canceled) {
				return ExitOK
			}
			return chatRuntimeError(stderr, options.json, err)
		}
		return ExitOK
	}
	if err := runFiniteChat(context.Background(), options, stdin, stdout); err != nil {
		return chatRuntimeError(stderr, options.json, err)
	}
	return ExitOK
}

func parseChat(args []string) (chatOptions, error) {
	if len(args) == 0 {
		return chatOptions{}, errors.New("usage: teamup chat members|channels|delete-channel|snapshot|history|inbox|show|acknowledge|send|deliveries|delivery|redeliver|clear-queue|dismiss|settings|watch")
	}
	result := chatOptions{command: args[0], values: make(map[string][]string)}
	positional := make([]string, 0, 1)
	for index := 1; index < len(args); index++ {
		argument := args[index]
		if argument == "--json" {
			if result.json {
				return chatOptions{}, errors.New("--json may appear only once")
			}
			result.json = true
			continue
		}
		if !strings.HasPrefix(argument, "--") {
			positional = append(positional, argument)
			continue
		}
		name := strings.TrimPrefix(argument, "--")
		if name == "yes" || name == "delete-native-session" {
			result.values[name] = append(result.values[name], "true")
			continue
		}
		if index+1 >= len(args) {
			return chatOptions{}, fmt.Errorf("--%s requires a value", name)
		}
		index++
		result.values[name] = append(result.values[name], args[index])
	}
	result.args = positional
	if err := validateChatOptions(result); err != nil {
		return chatOptions{}, err
	}
	return result, nil
}

func validateChatOptions(options chatOptions) error {
	allowed := func(names ...string) error {
		set := make(map[string]bool, len(names))
		for _, name := range names {
			set[name] = true
		}
		for name := range options.values {
			if !set[name] {
				return fmt.Errorf("unsupported option --%s", name)
			}
			if name != "to" && len(options.values[name]) != 1 {
				return fmt.Errorf("--%s may appear only once", name)
			}
		}
		return nil
	}
	switch options.command {
	case "members", "channels", "snapshot":
		if len(options.args) != 0 {
			return fmt.Errorf("teamup chat %s accepts no arguments", options.command)
		}
		return allowed()
	case "delete-channel":
		if len(options.args) != 1 {
			return errors.New("usage: teamup chat delete-channel CHANNEL [--yes] [--json]")
		}
		if options.json && one(options, "yes") == "" {
			return errors.New("--json deletion requires --yes")
		}
		return allowed("yes")
	case "history":
		if len(options.args) != 0 {
			return errors.New("teamup chat history accepts no positional arguments")
		}
		if err := allowed("after", "at-or-before", "limit", "channel", "sender", "recipient", "reply-to", "priority", "created-at-or-after", "created-before"); err != nil {
			return err
		}
		if err := validateChatPriority(options); err != nil {
			return err
		}
		return validateCursorOptions(options)
	case "inbox":
		if len(options.args) != 0 {
			return errors.New("teamup chat inbox accepts no positional arguments")
		}
		if err := allowed("after", "at-or-before", "limit"); err != nil {
			return err
		}
		return validateCursorOptions(options)
	case "show", "acknowledge":
		if len(options.args) != 1 {
			return fmt.Errorf("usage: teamup chat %s MESSAGE [--json]", options.command)
		}
		return allowed()
	case "deliveries":
		if len(options.args) != 0 {
			return errors.New("teamup chat deliveries accepts no positional arguments")
		}
		if err := allowed("message", "recipient", "state", "after-creation", "limit"); err != nil {
			return err
		}
		for _, name := range []string{"after-creation", "limit"} {
			if value := one(options, name); value != "" {
				parsed, err := strconv.ParseInt(value, 10, 64)
				if err != nil || parsed < 0 || name == "limit" && (parsed < 1 || parsed > 100) {
					return fmt.Errorf("invalid --%s", name)
				}
			}
		}
		if state := one(options, "state"); state != "" && !validCLIDeliveryState(state) {
			return errors.New("invalid --state")
		}
		return nil
	case "delivery":
		if len(options.args) != 1 {
			return errors.New("usage: teamup chat delivery DELIVERY [--json]")
		}
		return allowed()
	case "send":
		if len(options.args) != 0 {
			return errors.New("teamup chat send accepts no positional arguments")
		}
		if err := allowed("channel", "to", "text", "text-file", "format", "priority", "reply-to", "idempotency-key"); err != nil {
			return err
		}
		if one(options, "text") != "" && one(options, "text-file") != "" {
			return errors.New("send accepts only one of --text or --text-file")
		}
		format := one(options, "format")
		if format != "" && format != "text/plain" && format != "text/markdown" {
			return errors.New("--format must be text/plain or text/markdown")
		}
		if err := validateChatPriority(options); err != nil {
			return err
		}
		if key := one(options, "idempotency-key"); key != "" && !validCLIIdempotencyKey(key) {
			return errors.New("invalid --idempotency-key")
		}
	case "redeliver":
		if len(options.args) != 1 {
			return errors.New("usage: teamup chat redeliver MESSAGE --recipient ID --predecessor DELIVERY [--priority normal|priority] [--idempotency-key KEY] [--json]")
		}
		if err := allowed("recipient", "predecessor", "priority", "idempotency-key"); err != nil {
			return err
		}
		if one(options, "recipient") == "" || one(options, "predecessor") == "" {
			return errors.New("redeliver requires --recipient and --predecessor")
		}
		if err := validateChatPriority(options); err != nil {
			return err
		}
		if key := one(options, "idempotency-key"); key != "" && !validCLIIdempotencyKey(key) {
			return errors.New("invalid --idempotency-key")
		}
	case "dismiss":
		if len(options.args) != 1 {
			return errors.New("usage: teamup chat dismiss MEMBER --yes [--delete-native-session] [--expected-revision N] [--idempotency-key KEY] [--json]")
		}
		if err := allowed("yes", "delete-native-session", "expected-revision", "idempotency-key"); err != nil {
			return err
		}
		if one(options, "yes") == "" {
			return errors.New("teamup chat dismiss is final and requires --yes")
		}
		if key := one(options, "idempotency-key"); key != "" && !validCLIIdempotencyKey(key) {
			return errors.New("invalid --idempotency-key")
		}
	case "settings":
		if len(options.args) != 0 {
			return errors.New("usage: teamup chat settings [--allow-dismissed-rejoin on|off] [--json]")
		}
		if err := allowed("allow-dismissed-rejoin"); err != nil {
			return err
		}
		if value := one(options, "allow-dismissed-rejoin"); value != "" && value != "on" && value != "off" {
			return errors.New("--allow-dismissed-rejoin must be on or off")
		}
	case "clear-queue":
		if len(options.args) != 0 {
			return errors.New("usage: teamup chat clear-queue [--recipient ID] [--yes] [--idempotency-key KEY] [--json]")
		}
		if err := allowed("recipient", "yes", "idempotency-key"); err != nil {
			return err
		}
		if options.json && one(options, "yes") == "" {
			return errors.New("--json queue clearing requires --yes")
		}
		if key := one(options, "idempotency-key"); key != "" && !validCLIIdempotencyKey(key) {
			return errors.New("invalid --idempotency-key")
		}
	case "watch":
		if len(options.args) != 0 {
			return errors.New("teamup chat watch accepts no positional arguments")
		}
		if err := allowed("after"); err != nil {
			return err
		}
		if value := one(options, "after"); value != "" {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil || parsed < 0 || strconv.FormatInt(parsed, 10) != value {
				return errors.New("invalid --after")
			}
		}
	default:
		return fmt.Errorf("unknown chat command %q", options.command)
	}
	return nil
}

func validateChatPriority(options chatOptions) error {
	if value := one(options, "priority"); value != "" && value != "normal" && value != "priority" {
		return errors.New("--priority must be normal or priority")
	}
	return nil
}

func validCLIDeliveryState(value string) bool {
	switch value {
	case "pending", "executing", "succeeded", "failed", "outcome_unknown", "cancelled":
		return true
	default:
		return false
	}
}

func validateCursorOptions(options chatOptions) error {
	if one(options, "after") != "" && one(options, "at-or-before") != "" {
		return errors.New("--after and --at-or-before are mutually exclusive")
	}
	for _, name := range []string{"after", "at-or-before", "limit"} {
		if value := one(options, name); value != "" {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil || parsed < 0 || name == "limit" && (parsed < 1 || parsed > 100) {
				return fmt.Errorf("invalid --%s", name)
			}
		}
	}
	return nil
}

func one(options chatOptions, name string) string {
	if len(options.values[name]) == 0 {
		return ""
	}
	return options.values[name][0]
}

func hasJSONFlag(args []string) bool {
	for _, argument := range args {
		if argument == "--json" {
			return true
		}
	}
	return false
}

// ensureChatClient may start the server: a human's command is a use.
func ensureChatClient(ctx context.Context) (*chatAPIClient, error) {
	status, err := runtimecore.Ensure(ctx, "")
	if err != nil {
		return nil, errors.New("could not activate the project server")
	}
	return newChatAPIClient(status.SocketPath, chatIntentUse), nil
}

// probeChatClient finds a running server without starting it, for a watch's
// automatic reconnect, which is passive.
func probeChatClient(ctx context.Context) (*chatAPIClient, error) {
	status, err := runtimecore.Probe(ctx, "")
	if errors.Is(err, runtimecore.ErrNotRunning) {
		return nil, serverNotRunningError{}
	}
	if err != nil {
		return nil, fmt.Errorf("could not reach the project server: %w", err)
	}
	return newChatAPIClient(status.SocketPath, chatIntentPassive), nil
}

// serverNotRunningError is what a read reports on a stopped server. It keeps
// ErrNotRunning visible to errors.Is: the watch waits on it.
type serverNotRunningError struct{}

func (serverNotRunningError) Error() string {
	return "the project server is not running; reading never starts it (run teamup server ensure)"
}

func (serverNotRunningError) Unwrap() error { return runtimecore.ErrNotRunning }

func newChatAPIClient(socketPath, intent string) *chatAPIClient {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return localruntime.DialVerified(ctx, socketPath)
		},
	}
	return &chatAPIClient{http: &http.Client{Transport: transport}, intent: intent}
}

func (client *chatAPIClient) close() { client.http.CloseIdleConnections() }

func (client *chatAPIClient) request(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string) ([]byte, http.Header, error) {
	requestCtx := ctx
	var cancel context.CancelFunc
	if method != http.MethodGet || path != "/v1/events" && !strings.HasPrefix(path, "/v1/events?") {
		timeout := chatRequestTimeout
		if method == http.MethodPost && path == "/v1/messages" {
			if client.sendTimeout <= 0 {
				return nil, nil, errors.New("send timeout has not been resolved from the room snapshot")
			}
			timeout = client.sendTimeout
		}
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(requestCtx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("could not create local API request")
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", chatAuthorizationScheme+" "+handle)
	}
	intent := client.intent
	if intent == "" {
		intent = chatIntentUse
	}
	request.Header.Set(chatIntentHeader, intent)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errLocalAPITransport
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 25<<20))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errLocalAPITransport
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, response.Header, decodeCLIAPIError(response.StatusCode, data)
	}
	return data, response.Header, nil
}

func decodeCLIAPIError(status int, data []byte) error {
	value := struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{}
	if json.Unmarshal(data, &value) == nil && value.Error.Code != "" {
		return &cliAPIError{Status: status, Code: value.Error.Code, Message: value.Error.Message}
	}
	return &cliAPIError{Status: status, Code: "api_error", Message: fmt.Sprintf("local API returned HTTP %d", status)}
}

func (client *chatAPIClient) bootstrap(ctx context.Context, attached bool) (chatSession, error) {
	body := []byte(fmt.Sprintf(`{"attach_human":%t}`, attached))
	data, _, err := client.request(ctx, http.MethodPost, "/v1/sessions/operator", body, "", nil)
	if err != nil {
		return chatSession{}, err
	}
	value := struct {
		SessionHandle string `json:"session_handle"`
		Session       struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"session"`
		Member *struct {
			ID string `json:"id"`
		} `json:"member"`
	}{}
	if err := json.Unmarshal(data, &value); err != nil || value.SessionHandle == "" {
		return chatSession{}, errors.New("local API returned an invalid session response")
	}
	expires, err := time.Parse(time.RFC3339Nano, value.Session.ExpiresAt)
	if err != nil {
		return chatSession{}, errors.New("local API returned an invalid session deadline")
	}
	session := chatSession{Handle: value.SessionHandle, ExpiresAt: expires}
	if value.Member != nil {
		session.MemberID = value.Member.ID
	}
	return session, nil
}

// bootstrapChatClient only retries a bootstrap explicitly refused before
// issuing a session. A transport failure may have happened after issuance and
// cannot safely be replayed.
func bootstrapChatClient(ctx context.Context, attached bool, acquire func(context.Context) (*chatAPIClient, error)) (*chatAPIClient, chatSession, error) {
	bootstrapCtx, cancel := context.WithTimeout(ctx, chatBootstrapTimeout)
	defer cancel()
	for {
		client, err := acquire(bootstrapCtx)
		if err != nil {
			return nil, chatSession{}, err
		}
		session, err := client.bootstrap(bootstrapCtx, attached)
		if err == nil {
			return client, session, nil
		}
		client.close()
		// Both refusals prove no session was issued: server_stopping from the
		// repository fence, and not_admitted_draining from the activity gate.
		var apiErr *cliAPIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable ||
			apiErr.Code != "server_stopping" && apiErr.Code != "not_admitted_draining" {
			return nil, chatSession{}, err
		}
		select {
		case <-bootstrapCtx.Done():
			return nil, chatSession{}, bootstrapCtx.Err()
		case <-time.After(chatBootstrapRetryDelay):
		}
	}
}

func (client *chatAPIClient) closeSession(ctx context.Context, session chatSession) error {
	_, _, err := client.request(ctx, http.MethodDelete, "/v1/session", nil, session.Handle, nil)
	return err
}

// readOnlyChat reports whether a command only reads the room. Reading is not
// activity: it never starts the server and never extends its idle time, so a
// polling loop cannot keep an unused room alive.
func readOnlyChat(options chatOptions) bool {
	switch options.command {
	case "members", "channels", "snapshot", "history", "inbox", "show", "deliveries", "delivery":
		return true
	case "settings":
		return one(options, "allow-dismissed-rejoin") == ""
	}
	return false
}

func runFiniteChat(ctx context.Context, options chatOptions, stdin io.Reader, stdout io.Writer) error {
	attached := options.command == "inbox" || options.command == "acknowledge" || options.command == "send"
	acquire := ensureChatClient
	if readOnlyChat(options) {
		acquire = probeChatClient
	}
	client, session, err := bootstrapChatClient(ctx, attached, acquire)
	if err != nil {
		return err
	}
	defer client.close()
	return runFiniteChatWithSession(ctx, client, options, stdin, stdout, session)
}

func runFiniteChatWithClient(ctx context.Context, client *chatAPIClient, options chatOptions, stdin io.Reader, stdout io.Writer) error {
	attached := options.command == "inbox" || options.command == "acknowledge" || options.command == "send"
	session, err := client.bootstrap(ctx, attached)
	if err != nil {
		return err
	}
	return runFiniteChatWithSession(ctx, client, options, stdin, stdout, session)
}

func runFiniteChatWithSession(ctx context.Context, client *chatAPIClient, options chatOptions, stdin io.Reader, stdout io.Writer, session chatSession) error {
	closed := false
	defer func() {
		if closed {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
		defer cancel()
		_ = client.closeSession(closeCtx, session)
	}()
	stopHeartbeat := func() {}
	if session.MemberID != "" {
		stopHeartbeat = client.keepSessionAlive(ctx, session)
		defer stopHeartbeat()
	}
	if err := client.prepareChat(ctx, &options, session, stdin, stdout, interactiveInput(stdin) && !options.json); err != nil {
		return err
	}

	var output any
	var err error
	switch options.command {
	case "members":
		output, err = client.getObject(ctx, "/v1/members", session.Handle)
	case "channels":
		output, err = client.getObject(ctx, "/v1/channels", session.Handle)
	case "delete-channel":
		output, err = client.deleteChannel(ctx, options.args[0], one(options, "yes") != "", session, stdin, stdout)
	case "snapshot":
		output, err = client.getObject(ctx, "/v1/snapshot", session.Handle)
	case "history":
		output, err = client.history(ctx, options, session, false)
	case "inbox":
		output, err = client.history(ctx, options, session, true)
	case "show":
		output, err = client.getObject(ctx, "/v1/messages/"+url.PathEscape(options.args[0]), session.Handle)
	case "acknowledge":
		output, err = client.acknowledge(ctx, options.args[0], session)
	case "send":
		output, err = client.send(ctx, options, session, stdin)
	case "deliveries":
		output, err = client.deliveries(ctx, options, session)
	case "delivery":
		output, err = client.getObject(ctx, "/v1/deliveries/"+url.PathEscape(options.args[0]), session.Handle)
	case "redeliver":
		output, err = client.redeliver(ctx, options, session, stdin)
	case "clear-queue":
		output, err = client.clearQueue(ctx, options, session, stdin, stdout)
	case "settings":
		output, err = client.roomSettings(ctx, options, session)
	case "dismiss":
		// The retry line goes to stderr in JSON mode so stdout stays one document.
		var retry io.Writer = stdout
		if options.json {
			retry = os.Stderr
		}
		output, err = client.dismiss(ctx, options, session, retry)
	}
	if err != nil {
		return err
	}
	stopHeartbeat()
	closeCtx, cancel := context.WithTimeout(context.Background(), chatRequestTimeout)
	_ = client.closeSession(closeCtx, session)
	cancel()
	closed = true
	return writeChatOutput(stdout, options.command, output, options.json)
}

func (client *chatAPIClient) keepSessionAlive(ctx context.Context, session chatSession) func() {
	heartbeatCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(heartbeatDelay(session.ExpiresAt))
		defer timer.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-timer.C:
				expires, err := client.heartbeat(heartbeatCtx, session.Handle)
				if err != nil {
					return
				}
				timer.Reset(heartbeatDelay(expires))
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (client *chatAPIClient) getObject(ctx context.Context, path, handle string) (map[string]any, error) {
	data, _, err := client.request(ctx, http.MethodGet, path, nil, handle, nil)
	if err != nil {
		return nil, err
	}
	value := make(map[string]any)
	if err := decodeJSONObject(data, &value); err != nil {
		return nil, errors.New("local API returned invalid JSON")
	}
	return value, nil
}

func (client *chatAPIClient) deleteChannel(ctx context.Context, channelID string, confirmed bool, session chatSession, input io.Reader, output io.Writer) (map[string]any, error) {
	channel, err := client.getObject(ctx, "/v1/channels/"+url.PathEscape(channelID), session.Handle)
	if err != nil {
		return nil, err
	}
	if channel["global"] == true {
		return nil, errors.New("the global channel cannot be deleted")
	}
	revision, ok := numberInt64(channel["revision"])
	if !ok || revision < 1 {
		return nil, errors.New("local API returned an invalid channel revision")
	}
	if !confirmed {
		if _, err := fmt.Fprintf(output, "Delete #%v (%s) and all its Teamup-local history? This cannot be undone. Already delivered external messages cannot be recalled. Type yes: ", channel["name"], channelID); err != nil {
			return nil, err
		}
		answer, err := bufio.NewReader(input).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read channel deletion confirmation: %w", err)
		}
		if strings.TrimSpace(answer) != "yes" {
			return nil, errors.New("channel deletion was not confirmed")
		}
	}
	body, err := json.Marshal(map[string]any{"expected_revision": revision})
	if err != nil {
		return nil, err
	}
	data, _, err := client.request(ctx, http.MethodPost, "/v1/channels/"+url.PathEscape(channelID)+":delete", body, session.Handle, nil)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := decodeJSONObject(data, &result); err != nil {
		return nil, errors.New("local API returned invalid JSON")
	}
	result["channel_id"] = channelID
	return result, nil
}

func (client *chatAPIClient) history(ctx context.Context, options chatOptions, session chatSession, inbox bool) (map[string]any, error) {
	query := url.Values{}
	if after := one(options, "after"); after != "" {
		query.Set("after_sequence", after)
	} else if before := one(options, "at-or-before"); before != "" {
		query.Set("at_or_before_sequence", before)
	} else {
		snapshot, err := client.getObject(ctx, "/v1/snapshot", session.Handle)
		if err != nil {
			return nil, err
		}
		watermark, ok := numberInt64(snapshot["through_sequence"])
		if !ok {
			return nil, errors.New("local API snapshot omitted its durable watermark")
		}
		query.Set("at_or_before_sequence", strconv.FormatInt(watermark, 10))
	}
	for cliName, apiName := range map[string]string{
		"limit": "limit", "channel": "channel_id", "sender": "sender_member_id",
		"recipient": "recipient_member_id", "reply-to": "reply_to_message_id", "priority": "priority",
		"created-at-or-after": "created_at_or_after", "created-before": "created_before",
	} {
		if value := one(options, cliName); value != "" {
			query.Set(apiName, value)
		}
	}
	path := "/v1/messages"
	if inbox {
		path = "/v1/members/" + url.PathEscape(session.MemberID) + "/inbox"
	}
	return client.getObject(ctx, path+"?"+query.Encode(), session.Handle)
}

func numberInt64(value any) (int64, bool) {
	switch number := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseInt(string(number), 10, 64)
		return parsed, err == nil && parsed >= 0 && strconv.FormatInt(parsed, 10) == string(number)
	case float64:
		if number < 0 || number > 1<<53 || number != float64(int64(number)) {
			return 0, false
		}
		return int64(number), true
	default:
		return 0, false
	}
}

func decodeJSONObject(data []byte, target *map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON")
	}
	return nil
}

func (client *chatAPIClient) acknowledge(ctx context.Context, messageID string, session chatSession) (map[string]any, error) {
	message, err := client.getObject(ctx, "/v1/messages/"+url.PathEscape(messageID), session.Handle)
	if err != nil {
		return nil, err
	}
	recipients, ok := message["recipient_member_ids"].([]any)
	if !ok {
		return nil, errors.New("local API returned an invalid message recipient snapshot")
	}
	recipient := false
	for _, candidate := range recipients {
		if candidate == session.MemberID {
			recipient = true
			break
		}
	}
	if !recipient {
		return nil, &cliAPIError{Status: http.StatusForbidden, Code: "not_a_recipient", Message: "the attached human is not a recipient of this message"}
	}
	sequence, ok := numberInt64(message["accepted_sequence"])
	if !ok {
		return nil, errors.New("local API returned an invalid message sequence")
	}
	body, _ := json.Marshal(map[string]int64{"through_sequence": sequence})
	data, _, err := client.request(ctx, http.MethodPut, "/v1/members/"+url.PathEscape(session.MemberID)+"/inbox-cursor", body, session.Handle, nil)
	if err != nil {
		return nil, err
	}
	cursor := make(map[string]any)
	if err := decodeJSONObject(data, &cursor); err != nil {
		return nil, errors.New("local API returned invalid cursor JSON")
	}
	return map[string]any{"message": message, "through_sequence": cursor["through_sequence"]}, nil
}

func (client *chatAPIClient) send(ctx context.Context, options chatOptions, session chatSession, stdin io.Reader) (map[string]any, error) {
	if err := client.resolveSendTimeout(ctx, session.Handle); err != nil {
		return nil, err
	}
	text, err := readSendText(options, stdin)
	if err != nil {
		return nil, err
	}
	format := one(options, "format")
	if format == "" {
		format = "text/plain"
	}
	priority := one(options, "priority")
	if priority == "" {
		priority = "normal"
	}
	key := one(options, "idempotency-key")
	if key == "" {
		key, err = newCLIIdempotencyKey()
		if err != nil {
			return nil, errors.New("could not generate an idempotency key")
		}
	}
	request := map[string]any{
		"channel_id": one(options, "channel"), "recipient_member_ids": options.values["to"],
		"priority": priority, "content": map[string]string{"format": format, "text": text},
	}
	if value := one(options, "reply-to"); value != "" {
		request["reply_to_message_id"] = value
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, errors.New("could not encode the message request")
	}
	var data []byte
	for attempt := 0; attempt < 2; attempt++ {
		data, _, err = client.request(ctx, http.MethodPost, "/v1/messages", body, session.Handle, map[string]string{"Idempotency-Key": key})
		if !errors.Is(err, errLocalAPITransport) {
			break
		}
	}
	if err != nil {
		return nil, chatMutationError("send", key, err)
	}
	result := make(map[string]any)
	if err := decodeJSONObject(data, &result); err != nil {
		return nil, errors.New("local API returned invalid message JSON")
	}
	result["idempotency_key"] = key
	return result, nil
}

func (client *chatAPIClient) deliveries(ctx context.Context, options chatOptions, session chatSession) (map[string]any, error) {
	query := url.Values{}
	for cliName, apiName := range map[string]string{
		"message": "message_id", "recipient": "recipient_member_id", "state": "state",
		"after-creation": "after_creation_sequence", "limit": "limit",
	} {
		if value := one(options, cliName); value != "" {
			query.Set(apiName, value)
		}
	}
	path := "/v1/deliveries"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return client.getObject(ctx, path, session.Handle)
}

func (client *chatAPIClient) redeliver(ctx context.Context, options chatOptions, session chatSession, _ io.Reader) (map[string]any, error) {
	var err error
	key := one(options, "idempotency-key")
	if key == "" {
		key, err = newCLIIdempotencyKey()
		if err != nil {
			return nil, errors.New("could not generate an idempotency key")
		}
	}
	body, err := json.Marshal(map[string]any{
		"recipient_member_id":     one(options, "recipient"),
		"predecessor_delivery_id": one(options, "predecessor"),
		"priority":                defaultPriority(options),
	})
	if err != nil {
		return nil, errors.New("could not encode the redelivery request")
	}
	var data []byte
	path := "/v1/messages/" + url.PathEscape(options.args[0]) + "/deliveries"
	for attempt := 0; attempt < 2; attempt++ {
		data, _, err = client.request(ctx, http.MethodPost, path, body, session.Handle,
			map[string]string{"Idempotency-Key": key})
		if !errors.Is(err, errLocalAPITransport) {
			break
		}
	}
	if err != nil {
		return nil, chatMutationError("redeliver", key, err)
	}
	result := make(map[string]any)
	if err := decodeJSONObject(data, &result); err != nil {
		return nil, errors.New("local API returned invalid redelivery JSON")
	}
	result["idempotency_key"] = key
	return result, nil
}

func readSendText(options chatOptions, stdin io.Reader) (string, error) {
	if value := one(options, "text"); value != "" {
		if !utf8.ValidString(value) || len(value) > maxCLITextBytes {
			return "", errors.New("message text is not valid bounded UTF-8")
		}
		return value, nil
	}
	path := one(options, "text-file")
	reader := stdin
	var file *os.File
	if path != "-" {
		var err error
		file, err = os.Open(path)
		if err != nil {
			return "", errors.New("could not open the message text file")
		}
		defer file.Close()
		reader = file
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxCLITextBytes+1))
	if err != nil {
		return "", errors.New("could not read message text")
	}
	if len(data) == 0 || len(data) > maxCLITextBytes || !utf8.Valid(data) {
		return "", errors.New("message text is not valid bounded UTF-8")
	}
	return string(data), nil
}

func newCLIIdempotencyKey() (string, error) {
	value := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, value); err != nil {
		return "", err
	}
	return "cli-" + hex.EncodeToString(value), nil
}

func validCLIIdempotencyKey(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("._~-", char) {
			continue
		}
		return false
	}
	return true
}

func writeChatOutput(writer io.Writer, command string, value any, jsonOutput bool) error {
	if jsonOutput {
		encoder := json.NewEncoder(writer)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	object, _ := value.(map[string]any)
	switch command {
	case "members":
		return writeHumanMembers(writer, object["members"])
	case "channels":
		return writeHumanCollection(writer, object["channels"], []string{"id", "status", "global", "name"})
	case "delete-channel":
		_, err := fmt.Fprintf(writer, "Deleted channel %v and its Teamup-local history.\n", object["channel_id"])
		return err
	case "snapshot":
		project, _ := object["project"].(map[string]any)
		_, err := fmt.Fprintf(writer, "Project %v at durable sequence %v: %d members, %d channels\n", project["project_id"], object["through_sequence"], arrayLength(object["members"]), arrayLength(object["channels"]))
		return err
	case "history", "inbox":
		return writeHumanMessages(writer, object["messages"])
	case "show":
		return writeHumanMessage(writer, object)
	case "acknowledge":
		_, err := fmt.Fprintf(writer, "Acknowledged through sequence %v\n", object["through_sequence"])
		return err
	case "send":
		message, _ := object["message"].(map[string]any)
		if _, err := fmt.Fprintf(writer, "Stored %v at sequence %v (idempotency key %v)\n", message["id"], message["accepted_sequence"], object["idempotency_key"]); err != nil {
			return err
		}
		return writeHumanRecipientResults(writer, object["recipient_results"])
	case "deliveries":
		return writeHumanDeliveries(writer, object["deliveries"])
	case "delivery":
		return writeHumanDelivery(writer, object)
	case "redeliver":
		delivery, _ := object["delivery"].(map[string]any)
		if err := writeHumanDelivery(writer, delivery); err != nil {
			return err
		}
		_, err := fmt.Fprintf(writer, "Idempotency key: %v\n", object["idempotency_key"])
		return err
	case "dismiss":
		member, _ := object["member"].(map[string]any)
		cleanup, _ := object["cleanup"].(map[string]any)
		replayed := ""
		if value, _ := object["replayed"].(bool); value {
			replayed = " (replayed: this exact request was already recorded)"
		}
		_, err := fmt.Fprintf(writer, "%v: member %v is %v; dismissal %v; cleanup %v%s\n", object["result"], member["id"], member["membership"], object["dismissal_id"], cleanup["state"], replayed)
		return err
	case "settings":
		rejoin := "off"
		if allowed, _ := object["allow_dismissed_rejoin"].(bool); allowed {
			rejoin = "on"
		}
		_, err := fmt.Fprintf(writer, "Room settings (revision %v): dismissed conversations may rejoin as new members: %s\n", object["revision"], rejoin)
		return err
	case "clear-queue":
		_, err := fmt.Fprintf(writer, "Cleared %v pending deliveries for %v; excluded %v executing deliveries. History and native-accepted input are preserved.\nIdempotency key: %v\n", object["cancelled_count"], object["member_id"], object["excluded_executing_count"], object["idempotency_key"])
		return err
	}
	return errors.New("unsupported chat output")
}

func writeHumanDeliveries(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if err := writeHumanDelivery(writer, object); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanDelivery(writer io.Writer, delivery map[string]any) error {
	terminal := ""
	if reason, ok := delivery["reason"].(map[string]any); ok {
		terminal = fmt.Sprintf(" reason=%v: %v", reason["code"], reason["summary"])
	}
	_, err := fmt.Fprintf(writer, "%v priority=%v state=%v revision=%v recipient=%v%s\n",
		delivery["id"], delivery["priority"],
		delivery["state"], delivery["revision"], delivery["recipient_member_id"], terminal)
	return err
}

func writeHumanMembers(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		member, _ := item.(map[string]any)
		if _, err := fmt.Fprintf(writer, "%v %v (%v) membership=%v status=%v paused=%v", member["id"], member["display_name"], member["kind"], member["membership"], member["status"], member["delivery_paused"]); err != nil {
			return err
		}
		// Control mode applies to agents only; humans omit it.
		if control, ok := member["control_mode"]; ok && control != nil {
			if _, err := fmt.Fprintf(writer, " control=%v", control); err != nil {
				return err
			}
		}
		if reason, ok := member["reason"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, " reason=%v: %v", reason["code"], reason["summary"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanRecipientResults(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		result, _ := item.(map[string]any)
		recipient, _ := result["recipient"].(map[string]any)
		if _, err := fmt.Fprintf(writer, "  %v: %v (status=%v; paused=%v", result["recipient_member_id"], result["disposition"], recipient["status"], recipient["delivery_paused"]); err != nil {
			return err
		}
		if result["queue_location"] != nil {
			if _, err := fmt.Fprintf(writer, "; queue=%v", result["queue_location"]); err != nil {
				return err
			}
		}
		if priority, ok := result["priority_result"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, "; priority=%v/%v", priority["action"], priority["outcome"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, ")"); err != nil {
			return err
		}
		if reason, ok := result["reason"].(map[string]any); ok {
			if _, err := fmt.Fprintf(writer, " %v: %v", reason["code"], reason["summary"]); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanCollection(writer io.Writer, value any, fields []string) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		for index, field := range fields {
			if index != 0 {
				_, _ = io.WriteString(writer, "\t")
			}
			_, _ = fmt.Fprint(writer, object[field])
		}
		if _, err := io.WriteString(writer, "\n"); err != nil {
			return err
		}
	}
	return nil
}

func arrayLength(value any) int { values, _ := value.([]any); return len(values) }

func writeHumanMessages(writer io.Writer, value any) error {
	items, _ := value.([]any)
	for _, item := range items {
		object, _ := item.(map[string]any)
		if err := writeHumanMessage(writer, object); err != nil {
			return err
		}
	}
	return nil
}

func writeHumanMessage(writer io.Writer, message map[string]any) error {
	content, _ := message["content"].(map[string]any)
	_, err := fmt.Fprintf(writer, "[%v] %v %v -> %v: %v\n", message["accepted_sequence"], message["id"], message["sender_member_id"], message["recipient_member_ids"], content["text"])
	return err
}

func chatUsageError(stderr io.Writer, jsonOutput bool, message string) int {
	writeChatDiagnostic(stderr, jsonOutput, "usage_error", message)
	return ExitUsage
}

func chatRuntimeError(stderr io.Writer, jsonOutput bool, err error) int {
	code, message := "command_failed", err.Error()
	var apiErr *cliAPIError
	if errors.As(err, &apiErr) {
		code, message = apiErr.Code, apiErr.Message
	}
	writeChatDiagnostic(stderr, jsonOutput, code, message)
	return ExitFailure
}

func writeChatDiagnostic(stderr io.Writer, jsonOutput bool, code, message string) {
	if jsonOutput {
		_ = json.NewEncoder(stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
		return
	}
	_, _ = fmt.Fprintf(stderr, "teamup: %s\n", message)
}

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

func heartbeatDelay(expires time.Time) time.Duration {
	remaining := time.Until(expires)
	if remaining <= 0 {
		return minimumHeartbeatDelay
	}
	delay := remaining / 2
	if delay < minimumHeartbeatDelay && remaining > minimumHeartbeatDelay {
		return minimumHeartbeatDelay
	}
	if delay <= 0 {
		return time.Nanosecond
	}
	return delay
}

func (client *chatAPIClient) heartbeat(ctx context.Context, handle string) (time.Time, error) {
	data, _, err := client.request(ctx, http.MethodPost, "/v1/session:heartbeat", nil, handle,
		map[string]string{chatIntentHeader: chatIntentPassive})
	if err != nil {
		return time.Time{}, err
	}
	value := struct {
		Session struct {
			ExpiresAt string `json:"expires_at"`
		} `json:"session"`
	}{}
	if err := json.Unmarshal(data, &value); err != nil {
		return time.Time{}, errors.New("local API returned invalid heartbeat JSON")
	}
	expires, err := time.Parse(time.RFC3339Nano, value.Session.ExpiresAt)
	if err != nil {
		return time.Time{}, errors.New("local API returned an invalid heartbeat deadline")
	}
	return expires, nil
}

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
