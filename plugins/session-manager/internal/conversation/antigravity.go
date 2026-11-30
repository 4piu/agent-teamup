package conversation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

const (
	antigravityApp = "antigravity"
	agPlanner      = "PLANNER_RESPONSE"
	agGeneric      = "GENERIC"
)

type antigravityRow struct {
	Type      string
	Status    string
	Content   string
	StepIndex int64     `json:"step_index"`
	CreatedAt time.Time `json:"created_at"`
	ToolCalls []struct {
		Name string
		Args json.RawMessage
	} `json:"tool_calls"`
}

func antigravityLine(l diskLine) antigravityRow {
	var row antigravityRow
	if l.large || l.continuation != nil {
		return row
	}
	if err := json.Unmarshal(l.data, &row); err != nil {
		if !json.Valid(l.data) {
			log.Printf("Conversation history: skipped invalid JSON at byte %d", l.start)
		}
		return antigravityRow{}
	}
	return row
}

func (r antigravityRow) hasCalls() bool {
	return r.Type == agPlanner && len(r.ToolCalls) > 0
}

type antigravityResult struct {
	output string
	size   int
	failed bool
}

func (r antigravityRow) result() antigravityResult {
	return antigravityResult{strings.Clone(cut(r.Content, 4<<10)), len(r.Content), r.Status == "ERROR"}
}

func (r antigravityRow) id() string {
	return fmt.Sprintf("s%d", r.StepIndex)
}

func (r antigravityRow) items(results []antigravityResult) []adapter.HistoryItem {
	id := r.id()
	var items []adapter.HistoryItem
	switch r.Type {
	case "USER_INPUT":
		items = append(items, TextItem(id, "prompt", r.Content))
	case agPlanner:
		if r.Content != "" {
			items = append(items, TextItem(id, "reply", r.Content))
		}
		for i, call := range r.ToolCalls {
			var compact bytes.Buffer
			if len(call.Args) != 0 {
				// Args is a valid JSON value from the decoded row.
				_ = json.Compact(&compact, call.Args)
			}
			input := compact.String()
			tool := &adapter.HistoryTool{Name: call.Name, Summary: call.Name, Status: "running",
				Input: cut(input, 2<<10), InputBytes: len(input)}
			if call.Name == "run_command" {
				var args struct{ CommandLine string }
				_ = json.Unmarshal(call.Args, &args)
				tool.Summary = chars(line(args.CommandLine), 80)
			}
			if i < len(results) {
				result := results[i]
				tool.Status = "done"
				if result.failed {
					tool.Status = "failed"
				}
				tool.Output = result.output
				tool.OutputBytes = result.size
			}
			items = append(items, adapter.HistoryItem{ID: fmt.Sprintf("%s:%d", id, i), Kind: "tool", Tool: tool})
		}
	}
	for i := range items {
		items[i].At = r.CreatedAt
	}
	return items
}

// antigravityRecord extends a call row through its consecutive result rows.
// Backward reads discover the call by walking back through the result run.
func (s *diskScan) antigravityRecord(first diskLine, end int64, forward bool, state position) (diskLine, []adapter.HistoryItem, bool, error) {
	row := antigravityLine(first)
	scanningGroup := state.scanningGroup()
	canExtend := (forward && row.hasCalls()) || (!forward && row.Type == agGeneric)
	if !scanningGroup && !canExtend {
		return first, row.items(nil), row.hasCalls() && first.end == end, nil
	}

	group := diskLine{start: first.start, end: first.end}
	var results []antigravityResult
	resultCount := state.GroupResults
	if scanningGroup {
		if forward {
			group.start = state.Origin
			call, err := s.next(group.start, end)
			if err != nil {
				return group, nil, false, err
			}
			row = antigravityLine(call)
			if !row.hasCalls() {
				return group, nil, false, ErrCursor
			}
		} else {
			group.end = state.Origin
		}
	} else if !forward {
		results = append(results, row.result())
		resultCount = 1
		row = antigravityRow{}
	}
	continueGroup := func() diskLine {
		if forward {
			group.continuation = &position{Offset: group.end, Origin: group.start, Scan: scanGroupForward, GroupResults: resultCount}
		} else {
			group.continuation = &position{Offset: group.start, Origin: group.end, Scan: scanGroupBackward, GroupResults: resultCount}
		}
		return group
	}
	for (forward && group.end < end) || (!forward && group.start > 0) {
		if s.read >= boundaryBudget-blockSize && group.end-group.start > scanBudget {
			return continueGroup(), nil, false, nil
		}
		readBefore := s.read
		var l diskLine
		var err error
		if forward {
			l, err = s.next(group.end, end)
		} else {
			l, err = s.previous(group.start)
		}
		if err != nil {
			return group, nil, false, err
		}
		// The boundary scan may have run out of budget while looking at
		// a normal result row. Retry that row on the next read. If the
		// line itself is known to be oversized, it is a separate gap.
		if l.continuation != nil && readBefore >= boundaryBudget-scanBudget-blockSize && group.end-group.start > scanBudget {
			return continueGroup(), nil, false, nil
		}
		next := antigravityLine(l)
		if next.Type == agGeneric {
			resultCount++
			group.start, group.end = min(group.start, l.start), max(group.end, l.end)
			if group.end-group.start > scanBudget {
				results = nil
			} else if !forward || len(results) < len(row.ToolCalls) {
				results = append(results, next.result())
			}
			continue
		}
		if !forward && next.hasCalls() {
			group.start = l.start
			row = next
		}
		break
	}

	if !forward && !row.hasCalls() {
		// Results without a directly preceding call never make items.
		return group, nil, false, nil
	}
	open := group.end == end && resultCount < len(row.ToolCalls)
	if size := group.end - group.start; size > scanBudget {
		gap := gapItem("", group.start, size)
		gap.ID = row.id()
		return group, []adapter.HistoryItem{gap}, open, nil
	}
	if !forward {
		slices.Reverse(results)
	}
	return group, row.items(results), open, nil
}
