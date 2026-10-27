package configprovider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// The templates.json format. The file is one object: a template ID mapped to
// a template. A template carries today's session-manager profile fields
// without the machine keys (binary paths, state location). The room checks
// only the format here; whether a model or effort exists is checked when a
// worker is created, against the app's own list.
const (
	maxTemplates         = 64
	maxTemplateTextBytes = 16 << 10
)

var templateIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// TemplateAdapters are the shipping apps a template may name.
var TemplateAdapters = []string{"codex-app-server", "claude-stream-json", "opencode-service", "copilot-acp"}

var templateSandboxes = []string{"read-only", "workspace-write", "danger-full-access"}

// ValidateTemplates is the format check for templates.json. Each problem's
// Key is `<template-id>.<field>`; the provider adds the file name.
func ValidateTemplates(data []byte) []Problem {
	templates, order, err := objectFields(data)
	if err != nil {
		return []Problem{{Reason: err.Error()}}
	}
	var problems []Problem
	if len(templates) > maxTemplates {
		problems = append(problems, Problem{Reason: fmt.Sprintf("has more than %d templates", maxTemplates)})
	}
	sort.Strings(order)
	for _, id := range order {
		if !templateIDPattern.MatchString(id) {
			problems = append(problems, Problem{Key: id, Reason: "template ID must start with a lowercase letter and use only a-z, 0-9, '.', '_' or '-' (at most 64 characters)"})
			continue
		}
		problems = append(problems, validateTemplate(id, templates[id])...)
	}
	return problems
}

func validateTemplate(id string, raw json.RawMessage) []Problem {
	fields, order, err := objectFields(raw)
	if err != nil {
		reason := strings.TrimPrefix(err.Error(), "is not valid JSON: ")
		if strings.HasSuffix(err.Error(), "appears twice") {
			key, rest, _ := strings.Cut(err.Error(), ": ")
			return []Problem{{Key: id + "." + key, Reason: rest}}
		}
		return []Problem{{Key: id, Reason: "must be an object (" + reason + ")"}}
	}
	var problems []Problem
	bad := func(field, reason string) {
		problems = append(problems, Problem{Key: id + "." + field, Reason: reason})
	}
	text := func(field string, nullable bool) (string, bool) {
		value, present := fields[field]
		if !present {
			return "", false
		}
		if nullable && string(value) == "null" {
			return "", true
		}
		var s string
		if json.Unmarshal(value, &s) != nil {
			if nullable {
				bad(field, "must be a string or null")
			} else {
				bad(field, "must be a string")
			}
			return "", false
		}
		if len(s) > maxTemplateTextBytes || !utf8.ValidString(s) {
			bad(field, fmt.Sprintf("must be valid UTF-8 of at most %d bytes", maxTemplateTextBytes))
			return "", false
		}
		return s, true
	}
	allowed := map[string]bool{"adapter": true, "supported_version": true, "authentication_method": true, "model": true,
		"reasoning_effort": true, "sandbox": true, "approval_policy": true, "base_instructions": true, "allow_external_clients": true}
	for _, field := range order {
		if !allowed[field] {
			bad(field, "unknown key")
		}
	}
	adapter, ok := text("adapter", false)
	switch {
	case !ok && fields["adapter"] == nil:
		bad("adapter", "is required")
	case ok && !contains(TemplateAdapters, adapter):
		bad("adapter", "must be one of "+strings.Join(TemplateAdapters, ", "))
	}
	text("supported_version", false)
	text("authentication_method", false)
	text("model", false)
	text("reasoning_effort", true)
	text("base_instructions", false)
	sandbox := "danger-full-access"
	if s, ok := text("sandbox", false); ok {
		if !contains(templateSandboxes, s) {
			bad("sandbox", "must be one of "+strings.Join(templateSandboxes, ", "))
		}
		sandbox = s
	}
	approval := "never"
	if s, ok := text("approval_policy", false); ok {
		if s != "never" {
			bad("approval_policy", `must be "never" for a managed worker`)
		}
		approval = s
	}
	if value, present := fields["allow_external_clients"]; present {
		var b bool
		if json.Unmarshal(value, &b) != nil {
			bad("allow_external_clients", "must be true or false")
		} else if b && adapter != "codex-app-server" {
			bad("allow_external_clients", "is valid only for a codex-app-server template")
		}
	}
	if adapter == "copilot-acp" && (sandbox != "danger-full-access" || approval != "never") {
		bad("sandbox", `a copilot-acp template needs sandbox "danger-full-access" and approval_policy "never"`)
	}
	return problems
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
