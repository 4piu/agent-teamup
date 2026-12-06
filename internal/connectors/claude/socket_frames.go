package claude

import (
	"bufio"
	"encoding/json"
	"io"
	"time"
)

const (
	claudeMessagingSocketEnvironment = "CLAUDE_CODE_MESSAGING_SOCKET"
	claudeMessagingTokenEnvironment  = "CLAUDE_CODE_MESSAGING_TOKEN"
	socketSubmitTimeout              = 5 * time.Second
	maximumSocketPathBytes           = 4096
	maximumSocketTokenBytes          = 4096
)

func writeSocketSubmit(connection io.Writer, token, prompt string) error {
	auth, err := json.Marshal(map[string]any{"type": "auth", "token": token})
	if err != nil {
		return &DriverError{Operation: "encode-auth", DefiniteNoEffect: true, Cause: err}
	}
	message, err := json.Marshal(map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": prompt},
	})
	if err != nil {
		return &DriverError{Operation: "encode-message", DefiniteNoEffect: true, Cause: err}
	}
	writer := bufio.NewWriter(connection)
	if _, err = writer.Write(append(auth, '\n')); err != nil {
		return &DriverError{Operation: "write-auth", DefiniteNoEffect: true, Cause: err}
	}
	if _, err = writer.Write(append(message, '\n')); err != nil {
		return &DriverError{Operation: "write-message", OutcomeUnknown: true, Cause: err}
	}
	if err = writer.Flush(); err != nil {
		return &DriverError{Operation: "flush-message", OutcomeUnknown: true, Cause: err}
	}
	return nil
}
