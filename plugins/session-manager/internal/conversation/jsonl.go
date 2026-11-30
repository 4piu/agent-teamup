package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"log"
	"os"
)

const scanBudget = 8 << 20
const pageBudget = 192 << 10

type record struct {
	start, end int64
	items      []adapter.HistoryItem
}

func assemble(records []record, backward bool) []adapter.HistoryItem {
	items := []adapter.HistoryItem{}
	if backward {
		for n := len(records) - 1; n >= 0; n-- {
			items = append(items, records[n].items...)
		}
	} else {
		for _, r := range records {
			items = append(items, r.items...)
		}
	}
	return mergeItems(items)
}
func fits(items []adapter.HistoryItem) bool {
	if len(items) > 100 {
		return false
	}
	raw, _ := json.Marshal(items)
	return len(raw) <= pageBudget
}

// ReadJSONL reads a single bounded window directly from the native file. No
// offset is used as a path; only the host-resolved subject path is opened.
func ReadJSONL(ctx context.Context, path, app, subject string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	p := adapter.HistoryPage{Conversation: subject, Items: []adapter.HistoryItem{}}
	grouped := app == antigravityApp
	state, replaced, err := readPosition(subject, q, grouped)
	if err != nil {
		return p, err
	}
	p.Replaced = replaced
	if replaced {
		q = adapter.HistoryQuery{}
	}
	f, err := os.Open(path)
	if err != nil {
		return p, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return p, err
	}
	scan := &diskScan{f: f, size: info.Size(), ctx: ctx}
	defer recordStats(ctx, scan)
	end, err := scan.completeEnd()
	if err != nil {
		return p, err
	}
	if q.After != "" || q.Before != "" {
		valid := state.Offset <= end
		if valid && (grouped || (state.Scan == "" && state.Index == nil)) {
			boundary := state.Offset
			if state.Scan == "a" || state.Scan == "b" {
				// A long-line scan's offset can fall within the line.
				boundary = state.Origin
			}
			valid, err = scan.atLineStart(boundary, end)
			if err != nil {
				return p, err
			}
		}
		if valid && state.scanningGroup() {
			valid, err = scan.atLineStart(state.Origin, end)
			if err != nil {
				return p, err
			}
		}
		if !valid {
			if !grouped {
				return p, ErrCursor
			}
			p.Replaced = true
			q, state = adapter.HistoryQuery{}, position{Conversation: subject}
		}
	}
	initial := state
	after := q.After != ""
	pos := end
	if after || q.Before != "" {
		pos = state.Offset
	}
	openTail := int64(-1)
	var records []record
	kept := int64(0)
	stop := position{Conversation: subject, Offset: pos}
	for (after && pos < end) || (!after && pos > 0) || state.Index != nil || state.Scan != "" {
		if grouped && scan.read >= boundaryBudget-blockSize {
			break
		}
		var l diskLine
		forward := after || state.Index != nil
		switch {
		case state.scanningGroup():
			l = diskLine{start: pos, end: pos}
		case state.Scan != "":
			l, err = scan.resume(state, end)
		case forward:
			l, err = scan.next(pos, end)
		default:
			l, err = scan.previous(pos)
		}
		if err != nil {
			return p, err
		}
		var items []adapter.HistoryItem
		var open bool
		if grouped && l.continuation == nil && !l.large {
			l, items, open, err = scan.antigravityRecord(l, end, forward, state)
			if err != nil {
				return p, err
			}
		}
		if l.continuation != nil {
			stop = *l.continuation
			stop.Conversation = subject
			if after && l.continuation.Scan == "a" {
				item := gapItem(subject, l.start, l.end-l.start)
				item.Text = fmt.Sprintf("Part of the conversation was too large to show (over %.1f MB).", float64(l.end-l.start)/(1<<20))
				records = append(records, record{items: []adapter.HistoryItem{item}})
			}
			break
		}
		n := l.end - l.start
		if kept > 0 && kept+min(n, int64(scanBudget)) > scanBudget {
			break
		}
		if l.large {
			items = []adapter.HistoryItem{gapItem(subject, l.start, n-1)}
		} else if !grouped && json.Valid(l.data) {
			items = parseRecord(app, l.data, l.start)
		} else if !grouped {
			log.Printf("Conversation history: skipped invalid JSON at byte %d", l.start)
		}
		lo, hi := 0, len(items)
		if state.Index != nil {
			if *state.Index > len(items) {
				return p, ErrCursor
			}
			if after {
				lo = *state.Index
			} else {
				hi = *state.Index
			}
		}
		if grouped && hi > lo && len(records) > 0 {
			previous := assemble(records, !after)
			if !fits(append(previous, items[lo:hi]...)) {
				break
			}
		}
		if open {
			openTail = l.start
		}
		selected := []adapter.HistoryItem{}
		if after {
			i := lo
			for i < hi {
				trial := append(append([]adapter.HistoryItem(nil), selected...), items[i])
				if !fits(append(assemble(records, false), trial...)) {
					break
				}
				selected = trial
				i++
			}
			if len(selected) > 0 {
				records = append(records, record{items: selected})
			}
			if i < hi {
				stop = position{Conversation: subject, Offset: l.start, Index: &i}
				break
			}
			pos = l.end
		} else {
			i := hi
			for i > lo {
				trial := append([]adapter.HistoryItem{items[i-1]}, selected...)
				if !fits(append(trial, assemble(records, true)...)) {
					break
				}
				selected = trial
				i--
			}
			if len(selected) > 0 {
				records = append(records, record{items: selected})
			}
			if i > lo {
				stop = position{Conversation: subject, Offset: l.start, Index: &i}
				break
			}
			pos = l.start
		}
		kept += min(n, int64(scanBudget))
		scan.kept = max(scan.kept, kept)
		stop = position{Conversation: subject, Offset: pos}
		state = position{Conversation: subject}
		if kept >= scanBudget {
			break
		}
	}
	p.Items = assemble(records, !after)
	if after {
		p.Newer = encode(stop)
		if openTail >= 0 && stop.Offset == end && stop.Index == nil {
			p.Newer = cursor(subject, openTail)
		}
		if initial.Offset > 0 || initial.Index != nil {
			p.Older = encode(initial)
			if initial.Scan == "a" || initial.Scan == scanGroupForward {
				p.Older = cursor(subject, initial.Origin)
			}
		}
	} else {
		if stop.Offset > 0 || stop.Index != nil || stop.Scan != "" {
			p.Older = encode(stop)
		}
		p.Newer = cursor(subject, end)
		if openTail >= 0 {
			p.Newer = cursor(subject, openTail)
		}
		if q.Before != "" {
			p.Newer = encode(initial)
			if initial.Scan == "b" || initial.Scan == scanGroupBackward {
				p.Newer = cursor(subject, initial.Origin)
			}
		}
	}
	return p, nil
}
