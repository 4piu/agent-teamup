//go:build acceptance

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// WORKERVIEW B-1: the same native-shaped frames go to stdout and a real
// Claude-format history file. The host must read that file; no relay is faked.
// Only the explicit marker opts in. File barriers let the browser observe each
// stage before the next starts; each barrier has a bounded lifetime.
func (t *turns) workerview(f landed, cancel <-chan struct{}) {
	home := os.Getenv("CLAUDE_CONFIG_DIR")
	if home == "" {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, ".claude")
	}
	dir := filepath.Join(home, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(t.cwd, "-"))
	_ = os.MkdirAll(dir, 0700)
	history := filepath.Join(dir, t.session+".jsonl")
	record := func(v map[string]any) {
		v["timestamp"] = time.Now().UTC().Format(time.RFC3339Nano)
		v["sessionId"] = t.session
		file, err := os.OpenFile(history, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			panic(err)
		}
		_, err = fmt.Fprintln(file, mustJSON(v))
		_ = file.Close()
		if err != nil {
			panic(err)
		}
	}
	frame := func(id, kind string, content any) {
		v := map[string]any{"type": kind, "uuid": f.uuid + id, "message": map[string]any{"role": kind, "content": content}}
		record(v)
		emit(v)
	}
	wait := func(stage string) bool {
		for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); {
			if os.Remove(filepath.Join(t.records, "workerview-"+t.member+"-"+stage)) == nil {
				return true
			}
			select {
			case <-cancel:
				return false
			case <-time.After(30 * time.Millisecond):
			}
		}
		return false
	}
	record(map[string]any{"type": "user", "uuid": f.uuid, "message": map[string]any{"role": "user", "content": "WORKERVIEW scripted shell and edit"}})
	frame("-shell", "assistant", []any{map[string]any{"type": "tool_use", "id": f.uuid + "-tool-shell", "name": "Bash", "input": map[string]any{"command": "printf WORKERVIEW_SHELL"}}})
	output, err := exec.Command("sh", "-c", "printf WORKERVIEW_SHELL").CombinedOutput()
	frame("-shell-result", "user", []any{map[string]any{"type": "tool_result", "tool_use_id": f.uuid + "-tool-shell", "content": string(output), "is_error": err != nil}})
	if !wait("edit") {
		return
	}
	frame("-edit", "assistant", []any{map[string]any{"type": "tool_use", "id": f.uuid + "-tool-edit", "name": "Write", "input": map[string]any{"file_path": filepath.Join(t.cwd, "workerview.txt"), "content": "WORKERVIEW_EDIT"}}})
	err = os.WriteFile(filepath.Join(t.cwd, "workerview.txt"), []byte("WORKERVIEW_EDIT"), 0600)
	frame("-edit-result", "user", []any{map[string]any{"type": "tool_result", "tool_use_id": f.uuid + "-tool-edit", "content": "WORKERVIEW_EDIT", "is_error": err != nil}})
	if !wait("finish") {
		return
	}
	frame("-reply", "assistant", []any{map[string]any{"type": "text", "text": "WORKERVIEW complete"}})
	emit(map[string]any{"type": "result", "subtype": "success", "terminal_reason": "completed", "is_error": false, "result": "WORKERVIEW complete", "session_id": t.session, "user_message_uuid": f.uuid})
}
