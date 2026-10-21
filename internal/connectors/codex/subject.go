package codex

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const maxCodexSessionMetaBytes = 1 << 20

// validateCodexRootThread keeps the v1 profile scoped to root conversations.
// Codex 0.153.4 does not include session source in MCP request metadata, so the
// exact-version adapter checks the structured first record of its persisted
// native conversation before creating any Teamup state.
func validateCodexRootThread(subject string) error {
	path, err := codexRolloutPath(subject)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open Codex session metadata: %w", err)
	}
	defer file.Close()
	line, err := bufio.NewReaderSize(file, maxCodexSessionMetaBytes+1).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read Codex session metadata: %w", err)
	}
	if len(line) == 0 || len(line) > maxCodexSessionMetaBytes {
		return errors.New("Codex session metadata first record is missing or too large")
	}
	var record struct {
		Type    string `json:"type"`
		Payload struct {
			ID     string          `json:"id"`
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return errors.New("Codex session metadata first record is invalid")
	}
	if record.Type != "session_meta" || record.Payload.ID != subject {
		return errors.New("Codex session metadata does not match the requested thread")
	}
	var source any
	if err := json.Unmarshal(record.Payload.Source, &source); err != nil {
		return errors.New("Codex session source is invalid")
	}
	if value, ok := source.(string); ok && value != "" {
		return nil
	}
	if value, ok := source.(map[string]any); ok && len(value) == 1 {
		if _, subagent := value["subagent"]; subagent {
			return errors.New("Codex spawned subagents are not supported by this connector profile")
		}
		if _, internal := value["internal"]; internal {
			return errors.New("Codex internal threads are not supported by this connector profile")
		}
		if custom, ok := value["custom"].(string); ok && custom != "" {
			return nil
		}
	}
	return errors.New("Codex session source is not a supported root conversation")
}

// codexRolloutPath finds the persisted native rollout for a thread. Codex names
// a rollout either "...-<thread>.jsonl" or "...-<subject>_<thread>.jsonl"; when
// several files carry the thread, the newest by modification time wins and the
// lexically greatest name breaks a tie, so a later file replaces an older one.
func codexRolloutPath(subject string) (string, error) {
	home, err := codexStateHome()
	if err != nil {
		return "", err
	}
	var matches []string
	for _, name := range []string{"*-" + subject + ".jsonl", "*-" + subject + "_*.jsonl"} {
		found, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", name))
		if err != nil {
			return "", fmt.Errorf("locate Codex session metadata: %w", err)
		}
		matches = append(matches, found...)
	}
	var best string
	var bestTime time.Time
	for _, match := range matches {
		info, err := os.Stat(match)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		modified := info.ModTime()
		if best == "" || modified.After(bestTime) || modified.Equal(bestTime) && filepath.Base(match) > filepath.Base(best) {
			best, bestTime = match, modified
		}
	}
	if best == "" {
		return "", errors.New("Codex session metadata was not found")
	}
	return best, nil
}

func codexStateHome() (string, error) {
	if configured := os.Getenv("CODEX_HOME"); configured != "" {
		if !filepath.IsAbs(configured) {
			return "", errors.New("CODEX_HOME must be absolute")
		}
		return filepath.Clean(configured), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("resolve home directory for Codex session metadata")
	}
	return filepath.Join(home, ".codex"), nil
}
