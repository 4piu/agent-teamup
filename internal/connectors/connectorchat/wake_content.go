package connectorchat

import (
	"context"

	"github.com/4piu/agent-teamup/internal/settings"
)

// WakePrompt carries today's short hint and, when eligible, the complete
// passive inbox rendering. Emitters use Content only at an idle-start boundary.
type WakePrompt struct {
	Summary  string
	Content  string
	MaxBytes int
}

type WakeContentRoom interface {
	WakeMailbox(context.Context) (MailboxPage, settings.Settings, error)
	WakePresentationState() (map[string]any, bool)
}

func PrepareWakeFrom(ctx context.Context, source any, wake MailboxWake) WakePrompt {
	if reader, ok := source.(interface {
		PrepareWakePrompt(context.Context, MailboxWake) WakePrompt
	}); ok {
		return reader.PrepareWakePrompt(ctx, wake)
	}
	return WakePrompt{Summary: FormatMailboxSummary(wake.MailboxSummary)}
}

// PrepareWakePrompt performs the single permitted inbox read. Any uncertainty
// leaves Content empty, preserving the existing short wake.
func PrepareWakePrompt(ctx context.Context, room WakeContentRoom, wake MailboxWake) WakePrompt {
	result := WakePrompt{Summary: FormatMailboxSummary(wake.MailboxSummary)}
	if room == nil {
		return result
	}
	page, policy, err := room.WakeMailbox(ctx)
	if err != nil {
		return result
	}
	limit := policy.WakeInboxBytes
	if policy.MaxToolResultBytes < limit {
		limit = policy.MaxToolResultBytes
	}
	result.MaxBytes = int(limit)
	if limit <= 0 || page.HasMore || len(page.Messages)+len(page.Notices) == 0 {
		return result
	}
	for _, document := range page.Messages {
		complete, ok := document["complete"].(bool)
		if !ok || !complete {
			return result
		}
	}
	snapshot, pending := room.WakePresentationState()
	if pending {
		return result
	}
	presentation, err := MailboxPresentationFromSnapshot(wake.MemberID, snapshot, policy, func(text string) (int, error) {
		return len(result.Summary) + 1 + len(text), nil
	})
	if err != nil {
		return result
	}
	presentation.MaxBytes = int(limit)
	rendered, err := RenderMailboxPage(page, MailboxRequest{Limit: 100}, presentation)
	if err != nil || rendered.HasMore || rendered.Oversized || !rendered.AllComplete || len(rendered.PresentedIDs) != len(page.Messages)+len(page.Notices) {
		return result
	}
	result.Content = result.Summary + "\n" + rendered.Text
	if len(result.Content) > int(limit) {
		result.Content = ""
	}
	return result
}
