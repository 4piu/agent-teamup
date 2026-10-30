package connectorchat

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/messagewire"
)

type Message = messagewire.Message

type PrioritySummary struct {
	Count        int64   `json:"count"`
	OldestSentAt *string `json:"oldest_sent_at"`
}
type InstructionChange struct {
	Source    string `json:"source"`
	ChannelID string `json:"channel_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Revision  int64  `json:"revision"`
}
type LandingSummary struct {
	ThroughSequence int64           `json:"through_sequence"`
	Count           int64           `json:"count"`
	Urgent          PrioritySummary `json:"urgent"`
	Normal          PrioritySummary `json:"normal"`
	Low             PrioritySummary `json:"low"`
	Instructions    struct {
		ThroughSequence int64               `json:"through_sequence"`
		Changed         []InstructionChange `json:"changed"`
	} `json:"instructions"`
}
type LandingSettings struct {
	MessageCount                            int
	MessageBytes, BatchBytes, RouteCapacity int64
	BatchID                                 string
	Attempt                                 int64
	SelfMemberID, App                       string
	Members                                 []Member
	ChannelNames                            map[string]string
	PrivateMailChannels                     map[string]bool
}
type Prompt struct {
	BatchID string
	Text    string
}
type LandingPlan struct {
	Batch              *LandingBatch
	Prompt             Prompt
	AdvanceOnly        bool
	CapacityDiagnostic string
	Err                error
}

// PlanLanding has no clock or I/O. The caller supplies one fixed newest-L
// window and the actual native encoder. Read-ahead never causes backfill.
func PlanLanding(summary LandingSummary, newest []Message, rec DeliveryRecord, cfg LandingSettings, size func(Prompt) int) LandingPlan {
	var plan LandingPlan
	if cfg.MessageCount < 0 || cfg.MessageCount > 100 || cfg.MessageBytes < 512 || cfg.BatchBytes < cfg.MessageBytes || cfg.BatchBytes > 262144 || size == nil {
		plan.Err = errors.New("invalid landing settings or encoder")
		return plan
	}
	if summary.Count == 0 {
		return plan
	}
	budget := cfg.BatchBytes
	if cfg.RouteCapacity > 0 && cfg.RouteCapacity < budget {
		budget = cfg.RouteCapacity
		plan.CapacityDiagnostic = fmt.Sprintf("%s accepts at most %d bytes per batch; batches are split to fit.", cfg.App, cfg.RouteCapacity)
	}
	b := LandingBatch{ID: cfg.BatchID, Attempt: cfg.Attempt, Through: summary.ThroughSequence,
		InstructionsThrough: summary.Instructions.ThroughSequence, Shown: []ShownMessage{}, K: summary.Count, V: summary.Urgent.Count,
		MessageBytes: cfg.MessageBytes, BatchBytes: cfg.BatchBytes}
	if b.InstructionsThrough < rec.InstructionsThrough {
		b.InstructionsThrough = rec.InstructionsThrough
	}
	if len(summary.Instructions.Changed) > cfg.MessageCount {
		b.InstructionCount = int64(len(summary.Instructions.Changed))
	} else {
		for _, v := range summary.Instructions.Changed {
			b.Instructions = append(b.Instructions, LandingInstruction{Source: v.Source, ChannelID: v.ChannelID, Revision: v.Revision})
		}
	}
	window := append([]Message(nil), newest...)
	sort.SliceStable(window, func(i, j int) bool { return window[i].AcceptedSequence > window[j].AcceptedSequence })
	if len(window) > cfg.MessageCount {
		window = window[:cfg.MessageCount]
	}
	read := map[string]bool{}
	for _, v := range rec.ReadAhead {
		if v.Sequence > rec.DeliveredThrough {
			read[v.ID] = true
		}
	}
	eligible := []Message{}
	for _, m := range window {
		if m.AcceptedSequence <= rec.DeliveredThrough || m.AcceptedSequence > summary.ThroughSequence {
			plan.Err = errors.New("message outside fixed landing window")
			return plan
		}
		if read[m.ID] {
			b.K--
			if m.Priority == "urgent" {
				b.V--
			}
		} else {
			eligible = append(eligible, m)
		}
	}
	if b.K == 0 {
		plan.AdvanceOnly = true
		return plan
	}
	// Only the instruction references may collapse; message selection is never
	// extended beyond the one supplied window.
	base, err := RebuildLanding(b, nil, cfg)
	if err != nil {
		plan.Err = err
		return plan
	}
	if len(b.Instructions) > 0 && int64(size(base)) > budget {
		b.InstructionCount = int64(len(b.Instructions))
		b.Instructions = nil
	}
	selected := []Message{}
	for _, m := range eligible {
		body, err := landingBody(m, cfg)
		if err != nil {
			plan.Err = err
			return plan
		}
		candidate := b
		candidate.Shown = append(append([]ShownMessage{}, b.Shown...), ShownMessage{ID: m.ID, Cut: int64(len(body)) > cfg.MessageBytes})
		candidate.K--
		if m.Priority == "urgent" {
			candidate.V--
		}
		messages := append(append([]Message{}, selected...), m)
		prompt, err := RebuildLanding(candidate, messages, cfg)
		if err != nil {
			plan.Err = err
			return plan
		}
		n := size(prompt)
		if n < 0 {
			plan.Err = errors.New("native landing encoder failed")
			return plan
		}
		if int64(n) > budget {
			break
		}
		b = candidate
		selected = messages
	}
	// Persist displayed order, not selection order, for deterministic restart.
	for i, j := 0, len(b.Shown)-1; i < j; i, j = i+1, j-1 {
		b.Shown[i], b.Shown[j] = b.Shown[j], b.Shown[i]
	}
	prompt, err := RebuildLanding(b, selected, cfg)
	if err != nil {
		plan.Err = err
		return plan
	}
	if n := size(prompt); n < 0 || int64(n) > budget {
		plan.Err = errors.New("landing metadata exceeds native route capacity")
		return plan
	}
	plan.Batch = &b
	plan.Prompt = prompt
	return plan
}

// RebuildLanding uses the frozen batch inputs, even if current limits changed.
// Identity and cuts are frozen; names and Seen are current presentation values.
func RebuildLanding(b LandingBatch, messages []Message, cfg LandingSettings) (Prompt, error) {
	return rebuildLanding(b, messages, cfg, true)
}

// ErrLandingRouteCapacity means the current presentation cannot be admitted
// even after removing Seen. The actor handles it as DT-37 refusal.
var ErrLandingRouteCapacity = errors.New("landing metadata exceeds native route capacity")

// RebuildLandingAttempt applies the ruled re-landing overflow policy through
// the actual native encoder. Rendering never changes any stored batch field.
func RebuildLandingAttempt(b LandingBatch, messages []Message, cfg LandingSettings, size func(Prompt) int) (Prompt, error) {
	if size == nil {
		return Prompt{}, errors.New("native landing encoder is required")
	}
	prompt, err := rebuildLanding(b, messages, cfg, true)
	if err != nil {
		return Prompt{}, err
	}
	n := size(prompt)
	if n < 0 {
		return Prompt{}, errors.New("native landing encoder failed")
	}
	if int64(n) > b.BatchBytes || cfg.RouteCapacity > 0 && int64(n) > cfg.RouteCapacity {
		prompt, err = rebuildLanding(b, messages, cfg, false)
		if err != nil {
			return Prompt{}, err
		}
		n = size(prompt)
		if n < 0 {
			return Prompt{}, errors.New("native landing encoder failed")
		}
	}
	if cfg.RouteCapacity > 0 && int64(n) > cfg.RouteCapacity {
		return Prompt{}, ErrLandingRouteCapacity
	}
	// Name growth can exceed the stored batch byte setting after Seen is removed.
	return prompt, nil
}

func rebuildLanding(b LandingBatch, messages []Message, cfg LandingSettings, includeSeen bool) (Prompt, error) {
	var text strings.Builder
	switch len(b.Shown) {
	case 0:
		fmt.Fprintf(&text, "Teamup mail · batch %s", b.ID)
	case 1:
		fmt.Fprintf(&text, "Teamup mail: 1 message · batch %s", b.ID)
	default:
		fmt.Fprintf(&text, "Teamup mail: %d messages · batch %s", len(b.Shown), b.ID)
	}
	if b.InstructionCount > 0 {
		fmt.Fprintf(&text, "\nInstructions changed in %d places. Read them with read_instructions.", b.InstructionCount)
	} else {
		for _, v := range b.Instructions {
			if v.Source == "room" {
				fmt.Fprintf(&text, "\nInstructions changed (room revision %d). Read them with read_instructions.", v.Revision)
			} else {
				fmt.Fprintf(&text, "\nInstructions changed (#%s revision %d). Read them with read_instructions.", singleLine(cfg.ChannelNames[v.ChannelID]), v.Revision)
			}
		}
	}
	text.WriteString("\n\n")
	if b.K > 0 {
		which := "earlier"
		if len(b.Shown) == 0 {
			which = "new"
		}
		urgent := ""
		if b.V > 0 {
			urgent = fmt.Sprintf(" (%d urgent)", b.V)
		}
		if b.K == 1 {
			fmt.Fprintf(&text, "1 %s message%s is waiting. Read it with the inbox tool.", which, urgent)
		} else {
			fmt.Fprintf(&text, "%d %s messages%s are waiting. Read them with the inbox tool.", b.K, which, urgent)
		}
	}
	byID := map[string]Message{}
	for _, m := range messages {
		byID[m.ID] = m
	}
	for i, shown := range b.Shown {
		m, ok := byID[shown.ID]
		if !ok {
			return Prompt{}, fmt.Errorf("landing rebuild missing message %s", shown.ID)
		}
		if i > 0 || b.K > 0 {
			text.WriteString("\n\n")
		}
		body, err := landingBody(m, cfg)
		if err != nil {
			return Prompt{}, err
		}
		channel := "private"
		if m.ChannelID != "" && !cfg.PrivateMailChannels[m.ChannelID] {
			channel = "#" + singleLine(cfg.ChannelNames[m.ChannelID])
			if channel == "#" {
				channel = "#" + m.ChannelID
			} else {
				channel += " (" + m.ChannelID + ")"
			}
		}
		fmt.Fprintf(&text, "— %s · %s · %s · %s", m.ID, channel, landingSenderName(cfg, m), landingTimeLabel(m.CreatedAt, m.CreatedAt))
		switch m.Priority {
		case "urgent":
			text.WriteString(" · PRIORITY")
		case "low":
			text.WriteString(" · LOW")
		}
		if m.ReplyBy != nil {
			fmt.Fprintf(&text, " · Reply by %s", landingTimeLabel(*m.ReplyBy, m.CreatedAt))
		}
		seen := append([]messagewire.ReadState(nil), m.ReadState...)
		sort.SliceStable(seen, func(i, j int) bool {
			if seen[i].SeenAt == nil {
				return false
			}
			if seen[j].SeenAt == nil {
				return true
			}
			return landingSeenBefore(*seen[i].SeenAt, *seen[j].SeenAt)
		})
		names := []string{}
		for _, v := range seen {
			if v.MemberID != cfg.SelfMemberID && v.SeenAt != nil {
				names = append(names, landingMemberName(cfg, v.MemberID))
			}
		}
		if includeSeen && len(names) > 0 {
			fmt.Fprintf(&text, " · Seen by %s", strings.Join(names, ", "))
		}
		text.WriteByte('\n')
		if shown.Cut {
			body = utf8Excerpt(body, int(b.MessageBytes))
		}
		text.WriteString(body)
		if shown.Cut {
			fmt.Fprintf(&text, "\n… Read the rest with the message tool: %s", m.ID)
		}
		if len(m.Attachments) > 0 {
			text.WriteString("\nAttachments: ")
			for j, a := range m.Attachments {
				if j > 0 {
					text.WriteString(", ")
				}
				fmt.Fprintf(&text, "%s (%d)", singleLine(a.FileName), a.SizeBytes)
			}
		}
	}
	return Prompt{BatchID: b.ID, Text: text.String()}, nil
}

func landingSenderName(cfg LandingSettings, msg Message) string {
	if msg.SenderLabel != "" {
		return msg.SenderLabel
	}
	for _, m := range cfg.Members {
		if m.ID == msg.SenderMemberID && m.DisplayName != "" {
			return singleLine(m.DisplayName) + " (" + msg.SenderMemberID + ")"
		}
	}
	return msg.SenderMemberID
}

func landingMemberName(cfg LandingSettings, id string) string {
	for _, m := range cfg.Members {
		if m.ID == id && m.DisplayName != "" {
			return singleLine(m.DisplayName)
		}
	}
	return id
}
func landingBody(m Message, cfg LandingSettings) (string, error) {
	mentions := make([]renderMention, 0, len(m.Mentions))
	for _, v := range m.Mentions {
		mentions = append(mentions, renderMention{Start: v.Start, Length: v.Length, Kind: v.Kind, ID: v.ID, Name: v.Name, State: v.State})
	}
	return renderMentionText(m.Content.Text, mentions, MailboxPresentation{Members: cfg.Members, ChannelNames: cfg.ChannelNames})
}
