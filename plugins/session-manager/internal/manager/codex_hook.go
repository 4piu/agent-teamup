package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
)

// prepareCodexManagedHook installs only the project SessionStart hook needed
// by a managed App Server. The MCP server itself is injected request-locally.
// Provider hook trust is deliberately not granted here.
func prepareCodexManagedHook(workspace string) error {
	root, err := os.Lstat(workspace)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return errors.New("Codex workspace is unavailable or symlinked")
	}
	directory := filepath.Join(workspace, ".codex")
	if info, err := os.Lstat(directory); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("Codex project configuration directory is unsafe")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(directory, 0o700); err != nil {
			return errors.New("create Codex project configuration directory")
		}
	} else {
		return errors.New("inspect Codex project configuration directory")
	}
	path := filepath.Join(directory, "hooks.json")
	var before []byte
	mode := os.FileMode(0o600)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 1<<20 {
			return errors.New("Codex project hooks file is unsafe")
		}
		mode = info.Mode().Perm()
		before, err = os.ReadFile(path)
		if err != nil {
			return errors.New("read Codex project hooks")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("inspect Codex project hooks")
	}
	document := map[string]any{}
	if len(bytes.TrimSpace(before)) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(before))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return errors.New("Codex project hooks JSON is invalid")
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			return errors.New("Codex project hooks JSON has trailing data")
		}
	}
	hooks, ok := document["hooks"].(map[string]any)
	if !ok {
		if _, present := document["hooks"]; present {
			return errors.New("Codex project hooks must be an object")
		}
		hooks = map[string]any{}
		document["hooks"] = hooks
	}
	var groups []any
	if raw, present := hooks["SessionStart"]; present {
		groups, ok = raw.([]any)
		if !ok {
			return errors.New("Codex SessionStart hooks must be an array")
		}
	}
	wanted := map[string]any{
		"matcher": "^(startup|resume|clear|compact)$",
		"hooks": []any{map[string]any{
			"type": "mcp_tool", "server": "teamup", "tool": "attach",
			"input":   map[string]any{"native_subject": "${session_id}", "source": "${source}"},
			"timeout": json.Number("30"), "statusMessage": "Connecting this Codex thread to Teamup",
		}},
	}
	for _, raw := range groups {
		if reflect.DeepEqual(raw, wanted) {
			return nil
		}
		group, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		handlers, _ := group["hooks"].([]any)
		for _, handler := range handlers {
			entry, ok := handler.(map[string]any)
			if ok && entry["type"] == "mcp_tool" && entry["server"] == "teamup" && entry["tool"] == "attach" {
				return errors.New("conflicting Teamup Codex attach hook exists")
			}
		}
	}
	hooks["SessionStart"] = append(groups, wanted)
	after, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return errors.New("encode Codex project hooks")
	}
	after = append(after, '\n')
	temporary, err := os.CreateTemp(directory, ".teamup-hooks-*")
	if err != nil {
		return errors.New("stage Codex project hooks")
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(after); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	// Refuse a concurrent replacement instead of overwriting unrelated edits.
	current, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) || readErr == nil && !bytes.Equal(current, before) {
		return errors.New("Codex project hooks changed during managed setup")
	}
	return os.Rename(temporary.Name(), path)
}
