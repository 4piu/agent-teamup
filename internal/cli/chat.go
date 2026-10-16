package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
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
	http *http.Client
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
		return chatOptions{}, errors.New("usage: teamup chat members|channels|delete-channel|snapshot|history|inbox|show|acknowledge|send|dismiss|settings|watch")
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
		if name == "yes" || name == "summary" || name == "dry-run" || name == "apply" {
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
		if one(options, "summary") != "" {
			if len(options.values) != 1 {
				return errors.New("--summary accepts no other options")
			}
			return nil
		}
		if err := allowed("after", "channel", "limit"); err != nil {
			return err
		}
		return validateCursorOptions(options)
	case "show":
		if len(options.args) != 1 || !validMailboxID(options.args[0]) {
			return errors.New("usage: teamup chat show msg_ID|ntc_ID [--json]")
		}
		return allowed()
	case "acknowledge":
		if len(options.args) < 1 || len(options.args) > maxAcknowledgeIDs {
			return fmt.Errorf("usage: teamup chat acknowledge ID [ID...] [--json] (1 to %d msg_ or ntc_ IDs)", maxAcknowledgeIDs)
		}
		for _, id := range options.args {
			if !validMailboxID(id) {
				return fmt.Errorf("acknowledge accepts only msg_ or ntc_ IDs, not %q", id)
			}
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
	case "dismiss":
		if len(options.args) != 1 {
			return errors.New("usage: teamup chat dismiss MEMBER --yes [--expected-revision N] [--idempotency-key KEY] [--json]")
		}
		if err := allowed("yes", "expected-revision", "idempotency-key"); err != nil {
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
	case "status":
		if len(options.args) > 1 {
			return errors.New("usage: teamup chat status [available|busy|away] [--json]")
		}
		if len(options.args) == 1 && options.args[0] != "available" && options.args[0] != "busy" && options.args[0] != "away" {
			return errors.New("status must be available, busy or away")
		}
		return allowed()
	case "attachments":
		if len(options.args) != 0 {
			return errors.New("usage: teamup chat attachments [--order size|newest] [--channel CHANNEL] [--limit N] [--cursor CURSOR] [--json]")
		}
		if err := allowed("order", "channel", "limit", "cursor"); err != nil {
			return err
		}
		if order := one(options, "order"); order != "" && order != "size" && order != "newest" {
			return errors.New("--order must be size or newest")
		}
	case "mentions-backfill":
		usage := errors.New("usage: teamup chat mentions-backfill --mapping FILE (--dry-run [--through-sequence N] | --apply --through-sequence N --digest D [--idempotency-key K]) [--json]")
		if len(options.args) != 0 || one(options, "mapping") == "" || (one(options, "dry-run") == "") == (one(options, "apply") == "") {
			return usage
		}
		if one(options, "apply") != "" {
			if one(options, "through-sequence") == "" || one(options, "digest") == "" {
				return usage
			}
			if key := one(options, "idempotency-key"); key != "" && !validCLIIdempotencyKey(key) {
				return errors.New("invalid --idempotency-key")
			}
			return allowed("mapping", "apply", "through-sequence", "digest", "idempotency-key")
		}
		return allowed("mapping", "dry-run", "through-sequence")
	case "remove-attachment":
		if len(options.args) < 1 {
			return errors.New("usage: teamup chat remove-attachment ATTACHMENT [ATTACHMENT...] --yes [--json]")
		}
		for _, id := range options.args {
			if identity.Validate(id, "att") != nil {
				return fmt.Errorf("remove-attachment accepts only att_ IDs, not %q", id)
			}
		}
		if err := allowed("yes"); err != nil {
			return err
		}
		if one(options, "yes") == "" {
			return errors.New("removing an attachment deletes its file for good and requires --yes")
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
	if value := one(options, "priority"); value != "" && value != "urgent" && value != "normal" && value != "low" {
		return errors.New("--priority must be urgent, normal or low")
	}
	return nil
}

// maxAcknowledgeIDs is the API's pagination maximum, the most IDs one
// acknowledgment accepts.
const maxAcknowledgeIDs = 100

// validMailboxID reports a well-formed message or notice ID: the two kinds a
// mailbox holds. The server decides whether it exists and is the caller's;
// checking the shape first keeps one malformed ID from failing the whole
// acknowledgment after the request is sent.
func validMailboxID(value string) bool {
	return identity.Validate(value, "msg") == nil || identity.Validate(value, "ntc") == nil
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
