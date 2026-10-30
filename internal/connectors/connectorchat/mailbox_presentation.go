package connectorchat

import (
	"errors"

	"github.com/4piu/agent-teamup/internal/settings"
)

// MailboxPresentationFromSnapshot combines one coherent internal snapshot
// with the project's effective settings. It does not fetch, acknowledge or
// consume instructions. Callers obtain settings from the project config, not
// the room-settings API (which controls membership, not presentation limits).
func MailboxPresentationFromSnapshot(selfMemberID string, snapshot map[string]any, policy settings.Settings, encodedSize func(string) (int, error)) (MailboxPresentation, error) {
	if selfMemberID == "" || encodedSize == nil {
		return MailboxPresentation{}, errors.New("mailbox presentation requires the caller and its output encoder")
	}
	if err := policy.Validate(); err != nil {
		return MailboxPresentation{}, err
	}
	var document struct {
		AttachmentsDir string   `json:"attachments_dir"`
		Members        []Member `json:"members"`
		Channels       []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"channels"`
	}
	if err := decodeRenderDocument(snapshot, &document); err != nil {
		return MailboxPresentation{}, err
	}
	p := MailboxPresentation{SelfMemberID: selfMemberID, Members: document.Members,
		ChannelNames: make(map[string]string, len(document.Channels)),
		MaxBytes:     int(policy.MaxToolResultBytes), ExcerptBytes: int(policy.ExcerptBytes), EncodedSize: encodedSize,
		AttachmentsDir: document.AttachmentsDir}
	for _, channel := range document.Channels {
		p.ChannelNames[channel.ID] = channel.Name
		if channel.Kind == "private_mail" {
			p.ChannelNames[channel.ID] = "private"
		}
	}
	return p, nil
}
