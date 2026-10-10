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
