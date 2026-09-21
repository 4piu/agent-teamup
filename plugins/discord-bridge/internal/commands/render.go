package commands

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const truncationMarker = "\nOutput truncated."

type StatusView struct {
	ProjectID       string
	TeamupState     string
	DiscordState    string
	ManualHoldKnown bool
	ManualHold      bool
	Human           Member
	Agents          []Member
}

type RecentMessage struct {
	Message       teamup.Message
	SenderLabel   string
	ChannelLabel  string
	RecipientText string
	SourceLabel   string
	DeliveryState string
}

// RenderSendResult renders only stable public admission fields.
func RenderSendResult(result teamup.MessageAdmission) string {
	lines := []string{"Teamup message accepted.", "Message: " + safe(result.Message.ID)}
	if len(result.InitialDeliveries) != 0 {
		delivery := result.InitialDeliveries[0]
		lines = append(lines, "Delivery: "+safe(delivery.ID)+" ("+safe(delivery.InitialState)+")")
	}
	if result.IdempotencyReplayed {
		lines = append(lines, "Result: replay of the original interaction")
	}
	return BoundResponse(strings.Join(lines, "\n"))
}

// RenderStatus has deterministic ordering and excludes all connector-native,
// session, credential, path, and configuration fields by construction.
func RenderStatus(view StatusView) string {
	lines := []string{
		"Teamup status",
		"Project: " + suffixOrValue(view.ProjectID, 10),
		"Teamup: " + safe(orUnknown(view.TeamupState)),
		"Discord: " + safe(orUnknown(view.DiscordState)),
	}
	if view.ManualHoldKnown && !view.ManualHold {
		lines = append(lines, "Reachability: no manual server hold; remote access may stop when the room becomes idle")
	}
	if view.Human.ID != "" {
		lines = append(lines, "Human: "+memberLabel(view.Human)+"; "+onlineLabel(view.Human.Online))
	}
	agents := append([]Member(nil), view.Agents...)
	sort.Slice(agents, func(i, j int) bool {
		if agents[i].DisplayName == agents[j].DisplayName {
			return agents[i].ID < agents[j].ID
		}
		return agents[i].DisplayName < agents[j].DisplayName
	})
	for _, agent := range agents {
		line := "Agent: " + memberLabel(agent) + "; " + onlineLabel(agent.Online)
		if agent.Availability != "" {
			line += "; availability " + safe(agent.Availability)
		}
		if agent.WorkState != "" {
			line += "; work " + safe(agent.WorkState)
		}
		if len(agent.Methods) != 0 {
			methods := append([]Method(nil), agent.Methods...)
			sort.Slice(methods, func(i, j int) bool {
				if methods[i].ID == methods[j].ID {
					return methods[i].Version < methods[j].Version
				}
				return methods[i].ID < methods[j].ID
			})
			labels := make([]string, 0, len(methods))
			for _, method := range methods {
				label := method.Label
				if label == "" {
					label = method.ID
				}
				labels = append(labels, safe(label)+" v"+fmt.Sprint(method.Version))
			}
			line += "; methods " + strings.Join(labels, ", ")
		}
		lines = append(lines, line)
	}
	if len(agents) == 0 {
		lines = append(lines, "Agents: none")
	} else if common := commonMethods(agents); len(common) == 0 {
		lines = append(lines, "Common methods: none")
	} else {
		lines = append(lines, "Common methods: "+strings.Join(common, ", "))
	}
	return BoundResponse(strings.Join(lines, "\n"))
}

// RenderRecent renders at most ten caller-selected, human-addressed messages.
// Selection and inbox-cursor behavior remain responsibilities of the caller.
func RenderRecent(messages []RecentMessage) string {
	if len(messages) > maximumRecentLimit {
		messages = messages[:maximumRecentLimit]
	}
	if len(messages) == 0 {
		return "No recent Teamup messages addressed to the human."
	}
	parts := []string{"Recent Teamup messages"}
	for index, item := range messages {
		message := item.Message
		lines := []string{
			fmt.Sprintf("Message %d: %s", index+1, safe(message.ID)),
			"From: " + labelOrID(item.SenderLabel, message.SenderMemberID),
			"Channel: " + labelOrID(item.ChannelLabel, message.ChannelID),
			"Importance: " + safe(message.Importance),
			"Text: " + safe(message.Content.Text),
		}
		if item.RecipientText != "" {
			lines = append(lines, "Recipients: "+safe(item.RecipientText))
		}
		if message.ReplyToMessageID != "" {
			lines = append(lines, "Reply to Teamup "+safe(message.ReplyToMessageID))
		}
		if item.SourceLabel != "" {
			lines = append(lines, "Source: "+safe(item.SourceLabel))
		}
		if item.DeliveryState != "" {
			lines = append(lines, "Delivery: "+safe(item.DeliveryState))
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	return BoundResponse(strings.Join(parts, "\n\n"))
}

// RenderOutbound is the safe, bounded plain-text projection used when a
// human-addressed Teamup message is forwarded into the configured channel.
func RenderOutbound(item RecentMessage) string {
	message := item.Message
	lines := []string{
		"Teamup message " + safe(message.ID),
		"From: " + labelOrID(item.SenderLabel, message.SenderMemberID),
		"Channel: " + labelOrID(item.ChannelLabel, message.ChannelID),
		"Recipients: " + safe(item.RecipientText),
		"Importance: " + safe(message.Importance),
	}
	if message.ReplyToMessageID != "" {
		lines = append(lines, "Reply to Teamup "+safe(message.ReplyToMessageID))
	}
	if item.SourceLabel != "" {
		lines = append(lines, "Source: "+safe(item.SourceLabel))
	}
	lines = append(lines, "Text: "+safe(message.Content.Text))
	return BoundResponse(strings.Join(lines, "\n"))
}

// RenderError returns a bounded generic error without provider bodies or
// diagnostics. Callers should map detailed errors to a short public summary.
func RenderError(summary string) string {
	if strings.TrimSpace(summary) == "" {
		summary = "The request could not be completed."
	}
	return BoundResponse("Teamup request failed.\n" + safe(summary))
}

// EscapeDiscord neutralizes Discord markdown, links, custom emoji syntax, and
// user/role/channel mention initiators. allowed_mentions=[] remains mandatory
// at the transport boundary as defense in depth.
func EscapeDiscord(value string) string {
	if !utf8.ValidString(value) {
		return "invalid text"
	}
	var builder strings.Builder
	for _, current := range value {
		switch current {
		case '@':
			builder.WriteString("@\u200b")
		case '\\', '*', '_', '~', '`', '|', '>', '#', '[', ']', '(', ')', '<', '-', '+', '.', '=':
			builder.WriteByte('\\')
			builder.WriteRune(current)
		case '\x00', '\r':
			builder.WriteRune('\uFFFD')
		default:
			if current < 0x20 && current != '\n' && current != '\t' {
				builder.WriteRune('\uFFFD')
			} else {
				builder.WriteRune(current)
			}
		}
	}
	return builder.String()
}

// BoundResponse preserves valid UTF-8 and caps the encoded payload at the
// stricter byte interpretation of Discord's 2,000-character bound.
func BoundResponse(value string) string {
	if !utf8.ValidString(value) {
		value = "invalid text"
	}
	if len(value) <= discord.MaximumResponseBytes {
		return value
	}
	limit := discord.MaximumResponseBytes - len(truncationMarker)
	end := limit
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + truncationMarker
}

func safe(value string) string { return EscapeDiscord(value) }

func labelOrID(label, id string) string {
	if label == "" {
		return safe(id)
	}
	return safe(label) + " (" + safe(id) + ")"
}

func memberLabel(member Member) string { return labelOrID(member.DisplayName, member.ID) }

func onlineLabel(online bool) string {
	if online {
		return "online"
	}
	return "offline"
}

func suffixOrValue(value string, maximum int) string {
	if len(value) > maximum {
		value = value[len(value)-maximum:]
	}
	return safe(value)
}

func orUnknown(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}

func commonMethods(agents []Member) []string {
	var intersection map[string]Method
	participating := 0
	for _, agent := range agents {
		if !agent.Online {
			continue
		}
		current := make(map[string]Method, len(agent.Methods))
		for _, method := range agent.Methods {
			current[fmt.Sprintf("%s\x00%d", method.ID, method.Version)] = method
		}
		if participating == 0 {
			intersection = current
		} else {
			for key := range intersection {
				if _, exists := current[key]; !exists {
					delete(intersection, key)
				}
			}
		}
		participating++
	}
	if participating == 0 {
		return nil
	}
	keys := make([]string, 0, len(intersection))
	for key := range intersection {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		method := intersection[key]
		label := method.Label
		if label == "" {
			label = method.ID
		}
		result = append(result, safe(label)+" v"+fmt.Sprint(method.Version))
	}
	return result
}
