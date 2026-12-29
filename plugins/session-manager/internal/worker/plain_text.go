package worker

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// plainError is an error whose text the host wrote for people : it may
// reach a result or a reason as it is.
type plainError string

func (e plainError) Error() string { return string(e) }

var errHostRestarted error = plainError("The host restarted during this command.")

const roomCouldntApply = "The room couldn't apply this change."

// kindPhrase completes the fixed sentence for an unexpected error.
var kindPhrase = map[string]string{
	"create": "create the agent", "add_existing": "add the conversation", "start": "start the agent",
	"stop": "stop the agent", "clear": "clear the conversation", "compact": "compact the conversation",
	"change_model": "change the model", "change_autocompact": "change the auto-compact limit",
	"stop_task": "stop the current task", "remove": "remove the agent",
	"pause": "pause room delivery", "resume": "resume room delivery",
}

// unexpectedText is the sentence for an error no person can act on; the raw
// error is in the host's log line.
func unexpectedText(kind string) string {
	phrase := kindPhrase[kind]
	if phrase == "" {
		phrase = "finish the command"
	}
	return fmt.Sprintf("Couldn't %s because of an unexpected error. The details are in the host's log.", phrase)
}

// peopleText returns the text for an error that becomes a command's result
// text. Only text written for people passes; anything else is replaced
// by the kind's fixed sentence and logged with the command (log may be nil).
func peopleText(log func(string), commandID, kind, member string, err error) string {
	var userAction *adapter.UserActionError
	if errors.As(err, &userAction) {
		return userAction.Text
	}
	var plain plainError
	if errors.As(err, &plain) {
		return string(plain)
	}
	var refusal dispatchRefusal
	if errors.As(err, &refusal) {
		return string(refusal)
	}
	var failure dispatchFailure
	if errors.As(err, &failure) {
		return string(failure)
	}
	if log != nil {
		log(fmt.Sprintf("command %s %s for %s: %v", commandID, kind, member, err))
	}
	return unexpectedText(kind)
}

// roomRefusalText returns only the message for a room refusal (4xx).
func roomRefusalText(log func(string), step string, err error) (string, bool) {
	var refusal *teamup.ResponseError
	if !errors.As(err, &refusal) {
		return "", false
	}
	if refusal.Status < 400 || refusal.Status >= 500 {
		// A 5xx is no refusal: the step stays pending and is retried.
		return "", false
	}
	if log != nil {
		log(fmt.Sprintf("Room refused %s: HTTP %d %s: %s", step, refusal.Status, refusal.Code, refusal.Message))
	}
	if strings.TrimSpace(refusal.Message) != "" {
		return refusal.Message, true
	}
	return roomCouldntApply, true
}

// displayTurnFailure preserves line breaks and tabs, limiting the app's text by code point.
func displayTurnFailure(message string) *string {
	const max = 2000
	text := make([]rune, 0, min(len(message), max))
	for _, r := range message {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			continue
		}
		if len(text) == max {
			text[max-1] = '…'
			break
		}
		text = append(text, r)
	}
	if len(text) == 0 {
		return nil
	}
	return stringPtr(string(text))
}

func (a *Actor) failedTurnReason() string {
	return a.options.AppName + "'s last turn failed."
}
