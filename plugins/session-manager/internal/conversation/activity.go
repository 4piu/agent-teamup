// Package conversation reads app-owned histories without launching an app and
// translates recorded native activity frames. It keeps no transcript copy.
package conversation

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
func line(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
func chars(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// ToolText is shared by activity and saved tool summaries (WV-2, WV-3).
func ToolText(app, name string, input json.RawMessage) string {
	var encoded string
	if json.Unmarshal(input, &encoded) == nil && strings.HasPrefix(strings.TrimSpace(encoded), "{") && json.Valid([]byte(encoded)) {
		input = json.RawMessage(encoded)
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(input, &data)
	str := func(keys ...string) string {
		for _, k := range keys {
			var v string
			if json.Unmarshal(data[k], &v) == nil && v != "" {
				return v
			}
		}
		return ""
	}
	kind := "other"
	switch app {
	case "claude":
		switch name {
		case "Bash":
			kind = "shell"
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			kind = "edit"
		case "Read":
			kind = "read"
		case "Grep", "Glob":
			kind = "search"
		}
	case "codex":
		switch name {
		case "commandExecution":
			kind = "shell"
		case "fileChange":
			kind = "edit"
		case "webSearch":
			kind = "search"
		}
	case "opencode":
		switch name {
		case "shell", "bash":
			kind = "shell"
		case "edit", "write", "patch":
			kind = "edit"
		case "read":
			kind = "read"
		case "grep", "glob", "list":
			kind = "search"
		}
	case "copilot":
		switch name {
		case "bash", "shell":
			kind = "shell"
		case "apply_patch", "edit", "create":
			kind = "edit"
		case "view":
			kind = "read"
		case "grep", "glob":
			kind = "search"
		}
	}
	switch kind {
	case "shell":
		cmd := commandText(data["command"])
		if cmd == "" {
			cmd = commandText(data["cmd"])
		}
		if cmd != "" {
			return "Running " + chars(line(cmd), 80)
		}
		return "Running a command"
	case "edit", "read":
		paths := []string{}
		if p := str("file_path", "path", "notebook_path"); p != "" {
			paths = append(paths, p)
		}
		var changes []struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(data["changes"], &changes)
		for _, v := range changes {
			paths = append(paths, v.Path)
		}
		var patch string
		if json.Unmarshal(input, &patch) == nil {
			for _, l := range strings.Split(patch, "\n") {
				for _, prefix := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: "} {
					if strings.HasPrefix(l, prefix) {
						paths = append(paths, strings.TrimPrefix(l, prefix))
					}
				}
			}
		}
		if kind == "edit" && len(paths) > 1 {
			return fmt.Sprintf("Editing %d files", len(paths))
		}
		if len(paths) > 0 {
			verb := "Editing "
			if kind == "read" {
				verb = "Reading "
			}
			return chars(verb+line(filepath.Base(paths[0])), 120)
		}
		if kind == "edit" {
			return "Editing files"
		}
	case "search":
		return "Searching"
	}
	if name == "" {
		return "Using a tool"
	}
	return chars("Using "+line(name), 120)
}
func summary(app, name string, input json.RawMessage) string {
	s := ToolText(app, name, input)
	for _, p := range []string{"Running ", "Editing ", "Reading ", "Using "} {
		if strings.HasPrefix(s, p) {
			return cut(strings.TrimPrefix(s, p), 200)
		}
	}
	if s == "Searching" {
		return cut(name, 200)
	}
	return cut(s, 200)
}

// ActivityObserver belongs to one launch and is called in native frame order.
// Empty text is not a terminal event: the actor clears activity on turn end.
type ActivityObserver struct {
	App    string
	names  map[string]string
	active map[string]bool
}

func (o *ActivityObserver) Observe(raw []byte) (string, bool) {
	var f struct {
		Type    string `json:"type"`
		Method  string `json:"method"`
		Message struct {
			Content []struct {
				Type, Name string
				Input      json.RawMessage
			}
		} `json:"message"`
		Event struct {
			Delta struct {
				Type string `json:"type"`
			}
		} `json:"event"`
		Params struct {
			Item struct {
				Type           string `json:"type"`
				Tool           string `json:"tool"`
				CommandActions []struct {
					Command json.RawMessage `json:"command"`
				} `json:"commandActions"`
				Command json.RawMessage `json:"command"`
				Changes json.RawMessage `json:"changes"`
			}
		} `json:"params"`
		Data struct {
			ID, Name         string
			ToolName         string `json:"toolName"`
			Input, Arguments json.RawMessage
		} `json:"data"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return "", false
	}
	switch o.App {
	case "claude":
		if f.Type == "assistant" {
			for _, b := range f.Message.Content {
				if b.Type == "tool_use" {
					return ToolText(o.App, b.Name, b.Input), true
				}
			}
			for _, b := range f.Message.Content {
				if b.Type == "text" {
					return "Writing", true
				}
			}
		}
		if f.Type == "user" {
			for _, b := range f.Message.Content {
				if b.Type == "tool_result" {
					return "Thinking", true
				}
			}
		}
	case "codex":
		if f.Method == "item/agentMessage/delta" {
			return "Writing", true
		}
		item := f.Params.Item
		if item.Type == "commandExecution" || item.Type == "fileChange" || item.Type == "mcpToolCall" || item.Type == "webSearch" {
			if f.Method == "item/completed" {
				return "Thinking", true
			}
			if f.Method == "item/started" {
				cmd := item.Command
				if len(item.CommandActions) > 0 && len(item.CommandActions[0].Command) > 0 {
					cmd = item.CommandActions[0].Command
				}
				b, _ := json.Marshal(map[string]any{"command": cmd, "changes": item.Changes})
				name := item.Type
				if name == "mcpToolCall" {
					name = item.Tool
				}
				return ToolText(o.App, name, b), true
			}
		}
	case "opencode":
		if f.Type == "session.tool.input.started" {
			if o.names == nil {
				o.names = map[string]string{}
			}
			o.names[f.Data.ID] = f.Data.Name
		}
		if f.Type == "session.tool.called" {
			name := o.names[f.Data.ID]
			delete(o.names, f.Data.ID)
			if o.active == nil {
				o.active = map[string]bool{}
			}
			if f.Data.ID != "" {
				o.active[f.Data.ID] = true
			}
			return ToolText(o.App, name, f.Data.Input), true
		}
		if f.Type == "session.text.delta" {
			return "Writing", true
		}
		if strings.HasPrefix(f.Type, "session.tool.") && f.Type != "session.tool.input.started" && f.Type != "session.tool.input.ended" && f.Type != "session.tool.called" && o.active[f.Data.ID] {
			delete(o.active, f.Data.ID)
			return "Thinking", true
		}

	case "copilot":
		return CopilotActivity(raw)

	}
	return "", false
}

// CopilotActivity consumes the managed ACP session/update params. Recorded
// JSON-RPC envelopes and controller params carry the same update shape.
func CopilotActivity(raw []byte) (string, bool) {
	var f struct {
		Params json.RawMessage
		Update struct {
			Type        string `json:"sessionUpdate"`
			Kind, Title string
			Status      string          `json:"status"`
			RawInput    json.RawMessage `json:"rawInput"`
			Locations   []struct {
				Path string `json:"path"`
			} `json:"locations"`
		}
	}
	if json.Unmarshal(raw, &f) != nil {
		return "", false
	}
	if len(f.Params) > 0 {
		return CopilotActivity(f.Params)
	}
	u := f.Update
	if u.Type == "agent_message_chunk" {
		return "Writing", true
	}
	if u.Type == "tool_call_update" && (u.Status == "completed" || u.Status == "failed") {
		return "Thinking", true
	}
	if u.Type != "tool_call" {
		return "", false
	}
	name := map[string]string{"execute": "bash", "edit": "edit", "delete": "edit", "move": "edit", "read": "view", "search": "grep"}[u.Kind]
	if name == "" {
		return chars("Using "+line(u.Title), 120), true
	}
	input := u.RawInput
	if len(u.Locations) > 0 {
		paths := []map[string]string{}
		for _, l := range u.Locations {
			paths = append(paths, map[string]string{"path": l.Path})
		}
		input, _ = json.Marshal(map[string]any{"changes": paths})
	}
	return ToolText("copilot", name, input), true
}

// commandText handles native string and argv forms without executing either.
func commandText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var argv []string
	if json.Unmarshal(raw, &argv) != nil {
		return ""
	}
	if len(argv) >= 3 && (argv[1] == "-c" || argv[1] == "-lc") {
		switch filepath.Base(argv[0]) {
		case "sh", "bash", "dash", "zsh", "ksh", "fish", "csh", "tcsh":
			return argv[2]
		}
	}
	return strings.Join(argv, " ")
}
