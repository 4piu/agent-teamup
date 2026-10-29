package codex

import (
	"errors"
	"strings"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func renderStatusReceipt(value any, room any, p connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, error) {
	base, err := connectorchat.RenderMailboxReceipt(value, p)
	if err != nil {
		return base, err
	}
	if source, ok := room.(interface{ RecentProblems() []string }); ok {
		if lines := source.RecentProblems(); len(lines) != 0 {
			base.Text += "\n\nRecent problems:\n" + strings.Join(lines, "\n")
			base.EncodedBytes, err = p.EncodedSize(base.Text)
			if err == nil && base.EncodedBytes < 0 {
				return base, errors.New("model output encoder returned a negative size")
			}
			if err == nil && base.EncodedBytes > p.MaxBytes && !base.Oversized {
				base.Oversized = true
				base.Text = "[oversized result: exceeds max_tool_result_bytes; returned whole]\n" + base.Text
				base.EncodedBytes, err = p.EncodedSize(base.Text)
			}
		}
	}
	return base, err
}
