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
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// readOnlyChat reports whether a command only reads the room. Reading is not
// activity: it never starts the server and never extends its idle time, so a
// polling loop cannot keep an unused room alive. Reading the inbox never
// acknowledges anything either.
func readOnlyChat(options chatOptions) bool {
	switch options.command {
	case "members", "channels", "snapshot", "history", "inbox", "show", "attachments":
		return true
	case "status":
		return len(options.args) == 0
	case "settings":
		return one(options, "allow-dismissed-rejoin") == ""
	case "mentions-backfill":
		return one(options, "dry-run") != ""
	}
	return false
}

// attachedChat reports whether a command acts as the human member: its own
// mailbox (inbox, acknowledge, a notice) or a message it sends.
func attachedChat(options chatOptions) bool {
	switch options.command {
	case "inbox", "acknowledge", "send", "status":
		return true
	case "show":
		return strings.HasPrefix(options.args[0], "ntc_")
	}
	return false
}

func runFiniteChat(ctx context.Context, options chatOptions, stdin io.Reader, stdout io.Writer) error {
	attached := attachedChat(options)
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
	attached := attachedChat(options)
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
		output, err = client.history(ctx, options, session)
	case "inbox":
		output, err = client.inbox(ctx, options, session)
	case "show":
		output, err = client.show(ctx, options.args[0], session)
	case "acknowledge":
		output, err = client.acknowledge(ctx, options.args, session)
	case "send":
		output, err = client.send(ctx, options, session, stdin)
	case "settings":
		output, err = client.roomSettings(ctx, options, session)
	case "status":
		output, err = client.humanStatus(ctx, options.args, session)
	case "attachments":
		output, err = client.attachments(ctx, options, session)
	case "remove-attachment":
		output, err = client.removeAttachments(ctx, options.args, session)
	case "mentions-backfill":
		// Pages and the retry line go to stdout, or to stderr in JSON mode so
		// stdout stays one document.
		var pages, retry io.Writer = stdout, stdout
		if options.json {
			pages, retry = nil, os.Stderr
		}
		output, err = client.mentionsBackfill(ctx, options, session, pages, retry)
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

func (client *chatAPIClient) history(ctx context.Context, options chatOptions, session chatSession) (map[string]any, error) {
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
	return client.getObject(ctx, "/v1/messages?"+query.Encode(), session.Handle)
}

// mailboxPath is the human member's own mailbox resource.
func mailboxPath(session chatSession) (string, error) {
	if session.MemberID == "" {
		return "", errors.New("the operator session has no human member, so it has no mailbox")
	}
	return "/v1/members/" + url.PathEscape(session.MemberID), nil
}

// inbox reads one forward page of unread messages and notices, or with
// --summary only the counts. Reading never acknowledges.
func (client *chatAPIClient) inbox(ctx context.Context, options chatOptions, session chatSession) (map[string]any, error) {
	base, err := mailboxPath(session)
	if err != nil {
		return nil, err
	}
	if one(options, "summary") != "" {
		return client.getObject(ctx, base+"/inbox/summary", session.Handle)
	}
	query := url.Values{}
	for cliName, apiName := range map[string]string{"after": "after_sequence", "channel": "channel_id", "limit": "limit"} {
		if value := one(options, cliName); value != "" {
			query.Set(apiName, value)
		}
	}
	path := base + "/inbox"
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	result, err := client.getObject(ctx, path, session.Handle)
	if err != nil {
		return nil, err
	}
	// The text continuation hint repeats the channel filter; JSON output is
	// the server page unchanged.
	if channel := one(options, "channel"); channel != "" && !options.json {
		result["channel_filter"] = channel
	}
	return result, nil
}

// show reads a message, with each recipient's read state, or one of the
// human's own notices.
func (client *chatAPIClient) show(ctx context.Context, id string, session chatSession) (map[string]any, error) {
	if !strings.HasPrefix(id, "ntc_") {
		return client.getObject(ctx, "/v1/messages/"+url.PathEscape(id), session.Handle)
	}
	base, err := mailboxPath(session)
	if err != nil {
		return nil, err
	}
	return client.getObject(ctx, base+"/notices/"+url.PathEscape(id), session.Handle)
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

// acknowledge marks the human's own unread items read. The command is a use,
// recorded by its use-intent session bootstrap; the acknowledgment itself is
// a passive drain finalizer, so it is accepted while the server drains.
func (client *chatAPIClient) acknowledge(ctx context.Context, ids []string, session chatSession) (map[string]any, error) {
	base, err := mailboxPath(session)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string][]string{"ids": ids})
	if err != nil {
		return nil, errors.New("could not encode the acknowledgment request")
	}
	// A repeated acknowledgment keeps the first time, so a lost response is
	// safely retried once.
	var data []byte
	for attempt := 0; attempt < 2; attempt++ {
		data, _, err = client.request(ctx, http.MethodPost, base+"/inbox:acknowledge", body, session.Handle,
			map[string]string{chatIntentHeader: chatIntentPassive})
		if !errors.Is(err, errLocalAPITransport) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	result := make(map[string]any)
	if err := decodeJSONObject(data, &result); err != nil {
		return nil, errors.New("local API returned invalid acknowledgment JSON")
	}
	if _, ok := result["items"].([]any); !ok {
		return nil, errors.New("local API returned an invalid acknowledgment response")
	}
	return result, nil
}

func (client *chatAPIClient) send(ctx context.Context, options chatOptions, session chatSession, stdin io.Reader) (map[string]any, error) {
	text, err := readSendText(options, stdin)
	if err != nil {
		return nil, err
	}
	format := one(options, "format")
	if format == "" {
		format = "text/markdown"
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
