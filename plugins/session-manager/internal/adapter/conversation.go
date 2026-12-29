package adapter

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

type AppCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint"`
	Turn        *bool  `json:"turn"`
}

type SendResult struct {
	Outcome string  `json:"outcome"`
	Reply   *string `json:"reply"`
}

func Sent() SendResult { return SendResult{Outcome: "sent"} }

func Done(reply string) SendResult { return SendResult{Outcome: "done", Reply: &reply} }

func CommandLine(text string) (name, args string, command bool) {
	line, command := strings.CutPrefix(text, "/")
	if command {
		name, args, _ = strings.Cut(line, " ")
	}
	return name, args, command
}

func ConversationRefusal(err error) error {
	if err == nil {
		return nil
	}
	var action *UserActionError
	if errors.As(err, &action) {
		return err
	}
	return &UserActionError{Text: err.Error(), Err: err}
}

// SendText uses the native landing admission path with an ID unknown to the
// room connector. Only mail landings registered by the actor get receipts.
func SendText(ctx context.Context, app Adapter, text string) (SendResult, error) {
	if err := app.Land(ctx, uuid.NewString(), text); err != nil {
		return SendResult{}, ConversationRefusal(err)
	}
	return Sent(), nil
}

// ConversationWait completes an already admitted prompt without occupying
// the actor while the native app may still be running it.
type ConversationWait func(context.Context) (SendResult, error)

type ConversationSender interface {
	BeginSend(context.Context, Subject, string) (SendResult, ConversationWait, error)
}

func CutReply(text string) string {
	const limit = 65536
	if len(text) <= limit {
		return text
	}
	end := limit - len("…")
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…"
}

func BoundAppCommands(commands []AppCommand) []AppCommand {
	result := make([]AppCommand, 0, min(len(commands), 500))
	for _, command := range commands {
		command.Name = strings.TrimPrefix(command.Name, "/")
		if command.Name == "" || utf8.RuneCountInString(command.Name) > 128 {
			continue
		}
		command.Description = prefixRunes(command.Description, 1024)
		command.Hint = prefixRunes(command.Hint, 256)
		result = append(result, command)
		if len(result) == 500 {
			break
		}
	}
	return result
}

func prefixRunes(text string, limit int) string {
	for i := range text {
		if limit == 0 {
			return text[:i]
		}
		limit--
	}
	return text
}
