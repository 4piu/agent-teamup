package conversation

import (
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func TextItem(id, kind, text string) adapter.HistoryItem {
	return adapter.HistoryItem{ID: id, Kind: kind, Text: cut(text, 8<<10), TextBytes: len(text)}
}
func toolItem(id, app, name string, input json.RawMessage) adapter.HistoryItem {
	text := valueText(input)
	return adapter.HistoryItem{ID: id, Kind: "tool", Tool: &adapter.HistoryTool{Name: name, Summary: summary(app, name, input), Status: "running", Input: cut(text, 2<<10), InputBytes: len(text)}}
}
func resultItem(id string, output json.RawMessage, failed bool) adapter.HistoryItem {
	text := valueText(output)
	status := "done"
	if failed {
		status = "failed"
	}
	return adapter.HistoryItem{ID: id, Kind: "tool", Tool: &adapter.HistoryTool{Status: status, Output: cut(text, 4<<10), OutputBytes: len(text)}}
}
func valueText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) == nil {
		var texts []string
		for _, b := range blocks {
			if b.Text != "" {
				texts = append(texts, b.Text)
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}
	return string(raw)
}

var xmlEnvelope = regexp.MustCompile(`(?s)^<([A-Za-z_][A-Za-z0-9_:-]*)(?:\s[^>]*)?>`)

func hiddenCodex(text string) bool {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "# AGENTS.md instructions") {
		return true
	}
	match := xmlEnvelope.FindStringSubmatch(text)
	if match == nil {
		return false
	}
	end := "</" + match[1] + ">"
	// Closing the outer envelope must consume the entire user record.
	return strings.HasSuffix(text, end) && strings.Index(text, end) == len(text)-len(end)
}
func hiddenClaude(text string) bool {
	for _, p := range []string{"<command-name>", "<command-message>", "<local-command-stdout>", "<local-command-caveat>"} {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

// Claude records local commands and project command markers in either tag order.
var claudeCommandName = regexp.MustCompile(`<command-name>(/[^<>\s]+)</command-name>`)
var claudeCommandArgs = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)

func claudePrompt(text string) (string, bool) {
	if !hiddenClaude(text) {
		return text, true
	}
	if (!strings.HasPrefix(text, "<command-name>") && !strings.HasPrefix(text, "<command-message>")) ||
		!strings.Contains(text, "</command-message>") {
		return "", false
	}
	name := claudeCommandName.FindStringSubmatch(text)
	if name == nil {
		return "", false
	}
	if args := claudeCommandArgs.FindStringSubmatch(text); args != nil && args[1] != "" {
		return name[1] + " " + args[1], true
	}
	return name[1], true
}

func parseRecord(app string, raw []byte, offset int64) []adapter.HistoryItem {
	var f struct {
		Type             string `json:"type"`
		Subtype          string `json:"subtype"`
		Content          string `json:"content"`
		UUID             string `json:"uuid"`
		ID               string `json:"id"`
		Timestamp        string `json:"timestamp"`
		Ordinal          *int64 `json:"ordinal"`
		IsMeta           bool   `json:"isMeta"`
		IsCompactSummary bool   `json:"isCompactSummary"`
		Message          struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type, Role, Name         string
			CallID                   string `json:"call_id"`
			Content                  json.RawMessage
			Input, Arguments, Output json.RawMessage
		} `json:"payload"`
		Data struct {
			Content    json.RawMessage
			ToolCallID string `json:"toolCallId"`
			ToolName   string `json:"toolName"`
			Arguments  json.RawMessage
			Success    *bool
			Result     struct{ Content json.RawMessage }
		} `json:"data"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	id := f.ID
	if id == "" {
		id = f.UUID
	}
	if id == "" {
		id = strconv.FormatInt(offset, 10)
	}
	if app == "codex" {
		id = "o" + strconv.FormatInt(offset, 10)
	}
	items := []adapter.HistoryItem{}
	switch app {
	case "claude":
		if f.IsCompactSummary {
			return []adapter.HistoryItem{TextItem(id, "gap", "The conversation was compacted.")}
		}
		if f.Type == "system" && f.Subtype == "local_command" {
			text := strings.TrimPrefix(f.Content, "<local-command-stdout>")
			text = strings.TrimSuffix(text, "</local-command-stdout>")
			items = append(items, TextItem(id, "reply", text))
			break
		}
		if f.Type != "assistant" && f.Type != "user" {
			return nil
		}
		var blocks []struct {
			Type, Text, ID, Name string
			Input, Content       json.RawMessage
			ToolUseID            string `json:"tool_use_id"`
			IsError              bool   `json:"is_error"`
		}
		if json.Unmarshal(f.Message.Content, &blocks) != nil {
			if f.Type == "user" && !f.IsMeta {
				if text, show := claudePrompt(valueText(f.Message.Content)); show {
					items = append(items, TextItem(id, "prompt", text))
				}
			}
		} else {
			hasResult := false
			for _, b := range blocks {
				if b.Type == "tool_result" {
					hasResult = true
				}
			}
			var prompt []string
			for n, b := range blocks {
				switch b.Type {
				case "text":
					if f.Type == "assistant" {
						items = append(items, TextItem(id+":"+strconv.Itoa(n), "reply", b.Text))
					} else if !f.IsMeta && !hasResult {
						prompt = append(prompt, b.Text)
					}
				case "tool_use":
					if f.Type == "assistant" {
						items = append(items, toolItem(b.ID, app, b.Name, b.Input))
					}
				case "tool_result":
					items = append(items, resultItem(b.ToolUseID, b.Content, b.IsError))
				}
			}
			if len(prompt) > 0 {
				if text, show := claudePrompt(strings.Join(prompt, "\n")); show {
					items = append(items, TextItem(id, "prompt", text))
				}
			}
		}
	case "codex":
		if f.Type != "response_item" {
			return nil
		}
		p := f.Payload
		switch p.Type {
		case "message":
			var blocks []struct{ Type, Text string }
			_ = json.Unmarshal(p.Content, &blocks)
			var texts []string
			for _, b := range blocks {
				if (p.Role == "user" && b.Type == "input_text") || (p.Role == "assistant" && b.Type == "output_text") {
					texts = append(texts, b.Text)
				}
			}
			text := strings.Join(texts, "\n")
			if text != "" {
				if p.Role == "user" {
					if !hiddenCodex(text) {
						items = append(items, TextItem(id, "prompt", text))
					}
				} else {
					items = append(items, TextItem(id, "reply", text))
				}
			}
		case "function_call", "custom_tool_call":
			input := p.Arguments
			if len(input) == 0 {
				input = p.Input
			}
			item := codexTool(p.CallID, p.Name, input)

			items = append(items, item)
		case "function_call_output", "custom_tool_call_output":
			items = append(items, resultItem(p.CallID, p.Output, false))
		}
	case "copilot":
		d := f.Data
		switch f.Type {
		case "user.message":
			items = append(items, TextItem(id, "prompt", valueText(d.Content)))
		case "assistant.message":
			if text := valueText(d.Content); text != "" {
				items = append(items, TextItem(id, "reply", text))
			}
		case "tool.execution_start":
			items = append(items, toolItem(d.ToolCallID, app, d.ToolName, d.Arguments))
		case "tool.execution_complete":
			items = append(items, resultItem(d.ToolCallID, d.Result.Content, d.Success != nil && !*d.Success))
		}
	}
	at, _ := time.Parse(time.RFC3339Nano, f.Timestamp)
	for i := range items {
		items[i].At = at
	}
	return items
}

// OpenCodePart is one session_part row of an assistant message: its ordinal
// and its data, which has the shape of one inline content element.
type OpenCodePart struct {
	Ordinal int
	Data    []byte
}

type openCodeBlock struct {
	Type, ID, Name, Text string
	State                struct {
		Status         string
		Input, Content json.RawMessage
	}
}

// ParseOpenCode projects a materialized session_message row.
func ParseOpenCode(id, kind string, raw []byte) []adapter.HistoryItem {
	return ParseOpenCodeParts(id, kind, raw, nil)
}

// ParseOpenCodeParts projects a session_message row. An assistant row whose
// inline content is empty takes its content from parts, in the order given. A row with inline content ignores them.
func ParseOpenCodeParts(id, kind string, raw []byte, parts []OpenCodePart) []adapter.HistoryItem {
	var data struct {
		Text    string
		Time    struct{ Created int64 }
		Content []openCodeBlock
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	var items []adapter.HistoryItem
	if kind == "user" {
		items = append(items, TextItem(id, "prompt", data.Text))
	}
	if kind == "assistant" {
		for n, b := range data.Content {
			items = appendOpenCodeBlock(items, id, n, b)
		}
		if len(data.Content) == 0 {
			for _, p := range parts {
				var b openCodeBlock
				if json.Unmarshal(p.Data, &b) == nil {
					items = appendOpenCodeBlock(items, id, p.Ordinal, b)
				}
			}
		}
	}
	for i := range items {
		if data.Time.Created != 0 {
			items[i].At = time.UnixMilli(data.Time.Created).UTC()
		}
	}
	return items
}

func appendOpenCodeBlock(items []adapter.HistoryItem, id string, n int, b openCodeBlock) []adapter.HistoryItem {
	switch b.Type {
	case "text":
		items = append(items, TextItem(fmt.Sprintf("%s:%d", id, n), "reply", b.Text))
	case "tool":
		i := toolItem(b.ID, "opencode", b.Name, b.State.Input)
		i.Tool.Status = map[string]string{"completed": "done", "error": "failed"}[b.State.Status]
		if i.Tool.Status == "" {
			i.Tool.Status = "running"
		}
		out := valueText(b.State.Content)
		i.Tool.Output = cut(out, 4<<10)
		i.Tool.OutputBytes = len(out)
		items = append(items, i)
	}
	return items
}

// mergeItems preserves the tool call's position and enriches it with a later
// result. A page may contain a result whose call was in an earlier page.
func mergeItems(items []adapter.HistoryItem) []adapter.HistoryItem {
	out := make([]adapter.HistoryItem, 0, len(items))
	positions := map[string]int{}
	for _, item := range items {
		if n, ok := positions[item.ID]; ok {
			old := out[n]
			if item.Tool != nil && old.Tool != nil {
				if item.Tool.Name == "" {
					item.Tool.Name = old.Tool.Name
					item.Tool.Summary = old.Tool.Summary
					item.Tool.Input = old.Tool.Input
					item.Tool.InputBytes = old.Tool.InputBytes
				}
				if item.Tool.Status == "running" && old.Tool.Status != "running" {
					item.Tool.Status = old.Tool.Status
					item.Tool.Output = old.Tool.Output
					item.Tool.OutputBytes = old.Tool.OutputBytes
				}
			}
			out[n] = item
		} else {
			positions[item.ID] = len(out)
			out = append(out, item)
		}
	}
	return out
}
