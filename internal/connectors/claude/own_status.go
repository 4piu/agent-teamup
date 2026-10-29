package claude

import (
	"errors"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// The room's shared diagnostics sink owns retention, ordering and persistent
// warnings. Own-session status presents that snapshot whole, like the rest of
// a status receipt, including its usual oversized-result marker when needed.
func appendOwnStatusProblems(result connectorchat.RenderedMailbox, room any, presentation connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, error) {
	source, ok := room.(interface{ RecentProblems() []string })
	if !ok {
		return result, nil
	}
	lines := source.RecentProblems()
	if len(lines) == 0 {
		return result, nil
	}
	result.Text += "\n\nRecent problems:\n" + strings.Join(lines, "\n")
	size, err := presentation.EncodedSize(result.Text)
	if err != nil {
		return result, err
	}
	if size < 0 {
		return result, errors.New("model output encoder returned a negative size")
	}
	if size > presentation.MaxBytes && !result.Oversized {
		result.Oversized = true
		result.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + result.Text
		size, err = presentation.EncodedSize(result.Text)
	}
	result.EncodedBytes = size
	return result, err
}
