package claude

import (
	"context"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func claudeLimitObservation(subject, event, failure, promptID string, person bool, at time.Time, limits []connectorchat.RuntimeLimitWindow) localroom.LimitObservation {
	o := localroom.LimitObservation{Subject: subject, At: at}
	switch {
	case event == "stop_failure" && failure == "rate_limit":
		o.Source = "claude"
		o.ResetsAt = connectorchat.LatestExhaustedReset(limits)
	case event == "stop":
		o.Succeeded = true
		if id := nativePromptID(promptID); id != "" {
			o.Taken = []string{id}
		}
	case event == "user_prompt_submit" && person:
		o.PersonStarted = true
	}
	return o
}

func (connector *Connector) observeDeliveryLimit(ctx context.Context, room Room, subject, event, failure, promptID string, person bool, at time.Time) {
	observer, ok := room.(interface {
		ObserveLimitDelivery(context.Context, localroom.LimitObservation)
	})
	if !ok || connector.ownPort == nil {
		return
	}
	var limits []connectorchat.RuntimeLimitWindow
	if event == "stop_failure" && failure == "rate_limit" {
		connector.mu.Lock()
		root := connector.recordRoot
		connector.mu.Unlock()
		if root != "" {
			patch, _, _ := readRuntimeRecord(root, subject)
			limits = patch.Limits
		}
	}
	o := claudeLimitObservation(subject, event, failure, promptID, person, at, limits)
	if o.Source != "" || o.Succeeded || o.PersonStarted {
		observer.ObserveLimitDelivery(ctx, o)
	}
}

func nativePromptID(value string) string {
	canonical, err := canonicalSubject(value)
	if err == nil && value == canonical {
		return value
	}
	return ""
}

func (p *ownDeliveryPort) ownsPrompt(prompt string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, header := range p.lineage {
		if strings.Contains(prompt, header) {
			return true
		}
	}
	return false
}

func (p *ownDeliveryPort) ResumeBusy() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.activity == nil || p.activity.event != "stop" && p.activity.event != "stop_failure"
}

func deliveryHeader(prompt string) string {
	header, rest, _ := strings.Cut(prompt, "\n")
	if header == connectorchat.LimitResumeNote && rest != "" {
		header, _, _ = strings.Cut(rest, "\n")
	}
	return header
}

func isDeliveryPrompt(prompt string) bool {
	if strings.Contains(prompt, connectorchat.LimitResumeNote) {
		return true
	}
	for _, line := range strings.Split(prompt, "\n") {
		if tmuxBatchHeader.MatchString(line) {
			return true
		}
	}
	return false
}
