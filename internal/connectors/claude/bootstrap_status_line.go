package claude

import (
	"errors"
	"path/filepath"
	"strings"
)

const (
	statusLineArgs = "connector claude status-line"
	statusLineThen = " --then "
)

// Decision: wrap a project's own statusLine by keeping its other keys and
// carrying its command in the wrapper's --then argument. Serves: the owner's
// approval of a wrapper that runs the user's status line unchanged, with one
// exact uninstall. Evidence: the project statusLine object wins whole over the
// user's; bootstrap already owns hook groups in this file. Alternatives: a
// Teamup state file holding the original (a second place to keep in sync, and
// lost on destroy); settings.local.json (the user's own file). Cost: a longer
// command while installed.

// shellQuote quotes a value as one POSIX shell word.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// statusLineCommand is the wrapper's command, running inner after recording.
func statusLineCommand(executable, inner string) string {
	command := "teamup " + statusLineArgs
	if executable != "teamup" {
		command = shellQuote(executable) + " " + statusLineArgs
	}
	if inner != "" {
		command += statusLineThen + shellQuote(inner)
	}
	return command
}

// parseStatusLineCommand accepts only the exact forms statusLineCommand
// writes, with "teamup" or an absolute executable path; anything else,
// including a lookalike, is a foreign command.
func parseStatusLineCommand(command string) (executable, inner string, owned bool) {
	rest := command
	switch {
	case strings.HasPrefix(rest, "teamup "):
		executable, rest = "teamup", rest[len("teamup "):]
	case strings.HasPrefix(rest, "'"):
		word, remainder, ok := leadingQuotedWord(rest)
		if !ok || !filepath.IsAbs(word) || !strings.HasPrefix(remainder, " ") {
			return "", "", false
		}
		executable, rest = word, remainder[1:]
	default:
		return "", "", false
	}
	rest, found := strings.CutPrefix(rest, statusLineArgs)
	if !found {
		return "", "", false
	}
	if rest != "" {
		quoted, found := strings.CutPrefix(rest, statusLineThen)
		if !found {
			return "", "", false
		}
		value, ok := unquoteSingle(quoted)
		if !ok || value == "" {
			return "", "", false
		}
		inner = value
	}
	if statusLineCommand(executable, inner) != command {
		return "", "", false
	}
	return executable, inner, true
}

// leadingQuotedWord reads one shell word made of '…' segments joined by \'
// escapes, as shellQuote writes it, and returns the text after it.
func leadingQuotedWord(value string) (string, string, bool) {
	var out strings.Builder
	index := 0
	for index < len(value) {
		switch {
		case strings.HasPrefix(value[index:], `\'`):
			out.WriteByte('\'')
			index += 2
		case value[index] == '\'':
			end := strings.IndexByte(value[index+1:], '\'')
			if end < 0 {
				return "", "", false
			}
			out.WriteString(value[index+1 : index+1+end])
			index += end + 2
		default:
			return out.String(), value[index:], index > 0
		}
	}
	return out.String(), "", index > 0
}

// renderStatusLine installs, rewrites or removes the wrapper in a project
// settings document. An empty executable (inspection) keeps an owned wrapper
// as it is.
func renderStatusLine(document map[string]any, install bool, executable string) (bool, error) {
	raw, exists := document["statusLine"]
	if !exists {
		if !install {
			return false, nil
		}
		if executable == "" {
			executable = "teamup"
		}
		// The project object wins whole, so it starts with the user-scope
		// object's display keys. They are project settings from then on: a
		// reinstall never overwrites them. The user's command stays a dynamic
		// lookup.
		object := map[string]any{}
		for key, value := range userStatusLine() {
			if key != "type" && key != "command" {
				object[key] = value
			}
		}
		object["type"], object["command"] = "command", statusLineCommand(executable, "")
		document["statusLine"] = object
		return true, nil
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return false, errors.New("statusLine must be a JSON object")
	}
	command, _ := object["command"].(string)
	current, inner, owned := parseStatusLineCommand(command)
	switch {
	case install && owned:
		if executable == "" || executable == current {
			return false, nil
		}
		object["command"] = statusLineCommand(executable, inner)
		return true, nil
	case install:
		if object["type"] != "command" || command == "" {
			return false, errors.New("statusLine must be a command to be wrapped")
		}
		if executable == "" {
			executable = "teamup"
		}
		object["command"] = statusLineCommand(executable, command)
		return true, nil
	case owned && inner == "":
		delete(document, "statusLine")
		return true, nil
	case owned:
		object["command"] = inner
		return true, nil
	}
	return false, nil
}

// localStatusLineWarning reports a statusLine in settings.local.json, which
// takes precedence over the project wrapper so Claude never runs it.
func localStatusLineWarning(projectRoot string) string {
	data, _, existed, err := readBootstrapFile(projectRoot, filepath.Join(projectRoot, ".claude", "settings.local.json"))
	if err != nil || !existed {
		return ""
	}
	document, err := decodeJSONObject(data)
	if err != nil {
		return ""
	}
	if _, set := document["statusLine"]; !set {
		return ""
	}
	return ".claude/settings.local.json sets statusLine, which overrides Teamup's project status line and prevents new status-line observations (model, context, limits) until it is removed there"
}
