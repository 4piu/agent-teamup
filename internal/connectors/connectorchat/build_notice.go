package connectorchat

import (
	"encoding/json"
	"errors"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

// ConnectorBuildNotice is shown once per attached session whose connector
// build the server reports as different from its own. It isn't a refusal:
// work continues.
const ConnectorBuildNotice = "This Teamup connector's build differs from the server's; reconnect your harness's Teamup MCP server."

// BuildNotice is a pending notice tagged with the session that earned it.
type BuildNotice struct {
	Text              string
	SessionGeneration uint64
}

// BuildNoticeSource is implemented by a room that can hold the notice.
// Presentation is non-draining; consuming is bookkeeping after success.
type BuildNoticeSource interface {
	PendingConnectorBuildNotice() *BuildNotice
	ConsumeConnectorBuildNotice(*BuildNotice) bool
}

// WithConnectorBuild adds this build's identity to an attach body. Only an
// external connector reports one: a managed route runs the server's build.
func WithConnectorBuild(body []byte, build buildinfo.Identity) ([]byte, error) {
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, errors.New("attach body is not an object")
	}
	if _, managed := fields["managed_owner"]; managed {
		return nil, errors.New("a managed route does not report a connector build")
	}
	fields["connector_build"] = map[string]any{"revision": build.Revision, "dirty": build.Dirty}
	return json.Marshal(fields)
}

// DecorateBuildNotice appends the pending notice to a complete result when it
// fits, and says which notice it presented. A source without one, or a result
// with no room left, is returned unchanged.
func DecorateBuildNotice(base RenderedMailbox, source any, p MailboxPresentation) (RenderedMailbox, error) {
	var err error
	p, err = p.resolved()
	if err != nil {
		return RenderedMailbox{}, err
	}
	holder, ok := source.(BuildNoticeSource)
	if !ok || base.PresentedBuildNotice != nil || base.Oversized || p.MaxBytes <= 0 || p.EncodedSize == nil {
		return base, nil
	}
	pending := holder.PendingConnectorBuildNotice()
	if pending == nil {
		return base, nil
	}
	candidate := base.Text + "\n\n" + pending.Text
	size, err := p.EncodedSize(candidate)
	if err != nil {
		return RenderedMailbox{}, err
	}
	if size < 0 {
		return RenderedMailbox{}, errors.New("model output encoder returned a negative size")
	}
	if size > p.MaxBytes {
		return base, nil
	}
	result := base
	result.Text, result.EncodedBytes = candidate, size
	shown := *pending
	result.PresentedBuildNotice = &shown
	return result, nil
}

// ConsumePresentedBuildNotice is post-success bookkeeping: the notice is
// spent only when a result carrying it was actually delivered.
func ConsumePresentedBuildNotice(source any, shown *BuildNotice) {
	if holder, ok := source.(BuildNoticeSource); ok && shown != nil {
		holder.ConsumeConnectorBuildNotice(shown)
	}
}
