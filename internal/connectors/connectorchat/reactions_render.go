package connectorchat

import (
	"fmt"
	"strings"
)

type renderReactions struct {
	Items []struct {
		Emoji       string   `json:"emoji"`
		Count       int64    `json:"count"`
		MemberIDs   []string `json:"member_ids"`
		MoreMembers int64    `json:"more_members"`
	} `json:"items"`
	MoreEmoji int64 `json:"more_emoji"`
}

// reactionPlan is how much of each message's reactions line a result shows,
// by message ID: a count of whole emoji entries, reactionsSummary for the
// one-line count, or no entry for no line.
type reactionPlan map[string]int

const reactionsSummary = -1

// fitReactions spends only the budget a selected result leaves on reactions
// lines.
//
// Decision: select the page with every reactions line absent, then give each
// message in order the largest line that still fits: every emoji entry, a
// prefix of whole entries and "+K more emoji", a one-line count, or nothing.
// Serves: reactions are visible without changing what a read presents.
// Evidence: the contract fixes that the body comes first and is never cut for
// reactions, and that paging behaves exactly as before. Alternative:
// measuring reactions while selecting, which can withhold messages to show
// reactions. Cost: a few extra measurements per message with reactions,
// binary-searched over its entries; none for messages without.
func fitReactions(entries []renderedEntry, selected RenderedMailbox, maximum int, render func(reactionPlan) (RenderedMailbox, error)) (RenderedMailbox, error) {
	plan := reactionPlan{}
	best := selected
	fits := func(id string, form int) (RenderedMailbox, bool, error) {
		plan[id] = form
		candidate, err := render(plan)
		if err != nil || candidate.EncodedBytes > maximum {
			delete(plan, id)
			return RenderedMailbox{}, false, err
		}
		return candidate, true, nil
	}
	for _, entry := range entries {
		if entry.message == nil || len(entry.message.Reactions.Items) == 0 {
			continue
		}
		id, total := entry.message.ID, len(entry.message.Reactions.Items)
		candidate, ok, err := fits(id, total)
		if err != nil {
			return RenderedMailbox{}, err
		}
		if ok {
			best = candidate
			continue
		}
		shown := 0
		for low, high := 1, total-1; low <= high; {
			middle := (low + high) / 2
			candidate, ok, err := fits(id, middle)
			if err != nil {
				return RenderedMailbox{}, err
			}
			if ok {
				best, shown, low = candidate, middle, middle+1
			} else {
				high = middle - 1
			}
		}
		if shown > 0 {
			plan[id] = shown
			continue
		}
		if candidate, ok, err = fits(id, reactionsSummary); err != nil {
			return RenderedMailbox{}, err
		} else if ok {
			best = candidate
		}
	}
	return best, nil
}

// writeRenderedReactions writes one line, after attachments and before read
// state, in the planned form: "Reactions: 👍 3 (Hooman, Codex-PM, +1) · ✅ 1
// (Claude-PM)", then "· +K more emoji (reactions tool)" when some are left
// out, or "Reactions: N emoji (reactions tool)". It names members, never IDs.
func writeRenderedReactions(text *strings.Builder, message *renderMessage, form int, labels map[string]string, members []Member) {
	items := message.Reactions.Items
	total := int64(len(items)) + message.Reactions.MoreEmoji
	switch {
	case len(items) == 0 || form == 0:
		return
	case form == reactionsSummary:
		fmt.Fprintf(text, "Reactions: %d emoji (reactions tool)\n", total)
		return
	}
	if form > len(items) {
		form = len(items)
	}
	entries := make([]string, 0, form+1)
	for _, item := range items[:form] {
		names := make([]string, 0, len(item.MemberIDs)+1)
		for _, id := range item.MemberIDs {
			names = append(names, reactorName(id, labels, members))
		}
		if item.MoreMembers > 0 {
			names = append(names, fmt.Sprintf("+%d", item.MoreMembers))
		}
		entries = append(entries, fmt.Sprintf("%s %d (%s)", item.Emoji, item.Count, strings.Join(names, ", ")))
	}
	if more := total - int64(form); more > 0 {
		entries = append(entries, fmt.Sprintf("+%d more emoji (reactions tool)", more))
	}
	fmt.Fprintf(text, "Reactions: %s\n", strings.Join(entries, " · "))
}

// reactorName is a snapshot member's label in this result, else their display
// name. A label may carry the result's usual "Name [id-suffix]" for members
// whose names are equal; that is the label convention, not a raw ID. A reactor
// missing from the presentation snapshot shows as "unlisted member":
// dismissed, or joined after the snapshot, which is read apart from the
// message. The result's own label for such a member is their raw ID, which
// the line never shows; the reactions tool names them.
func reactorName(id string, labels map[string]string, members []Member) string {
	for _, member := range members {
		if member.ID != id {
			continue
		}
		if label := labels[id]; label != "" {
			return label
		}
		if name := singleLine(member.DisplayName); name != "" {
			return name
		}
	}
	return "unlisted member"
}
