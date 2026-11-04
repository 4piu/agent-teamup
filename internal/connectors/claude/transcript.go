package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// Decision: read runtime items from the session transcript in the Stop and
// SessionStart command hooks. Serves: sessions where Claude never runs the
// status line (the VS Code extension, SDK), whose hooks still run. Evidence:
// every hook input carries the documented transcript_path; each main
// assistant record carries model, effort, version, cwd, branch and usage
// (undocumented format, observed on 2.1.296). Alternatives: a connector
// follower polling the file (needs the path the hook has, re-reads a large
// file); accepting activity only. Cost: one backward read per turn, and a
// format change shows as stale items, never invented ones.

const (
	transcriptSource    = "claude.transcript"
	transcriptChunkSize = 64 << 10
	// transcriptTailWindow bounds a hook's read: only the last 4 MiB of a
	// transcript are scanned, whatever its size (connector.md §4.3, R-2).
	transcriptTailWindow = 4 << 20
)

// transcriptAssistant is the part of a transcript assistant record Teamup reads.
type transcriptAssistant struct {
	Type        string    `json:"type"`
	SessionID   string    `json:"sessionId"`
	IsSidechain *bool     `json:"isSidechain"`
	Timestamp   time.Time `json:"timestamp"`
	Version     string    `json:"version"`
	Cwd         string    `json:"cwd"`
	GitBranch   string    `json:"gitBranch"`
	Effort      *string   `json:"effort"`
	Message     struct {
		Model string `json:"model"`
		Usage *struct {
			Input         *int64 `json:"input_tokens"`
			CacheCreation *int64 `json:"cache_creation_input_tokens"`
			CacheRead     *int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// lastTranscriptAssistant reads the transcript backward to the newest
// complete main-conversation assistant record of the session, as visible
// when the read starts: the size is fixed then, so a concurrent append does
// not move the scan, and a partial last line or chunk fragment is never
// parsed as a record. Stop is a convenient boundary, not a guarantee that
// the turn's last record is already written; an older record keeps its own
// time. Memory holds the chunk and one line. found is false when there is
// no such record.
func lastTranscriptAssistant(path, sessionID string) (record transcriptAssistant, found bool, err error) {
	record, found, _, err = scanTranscript(path, sessionID)
	return record, found, err
}

// scanTranscript reads the transcript backward once for the newest main
// assistant record and the newest title (see titleScan). It stops when both
// are settled, or at the file's start.
func scanTranscript(path, sessionID string) (record transcriptAssistant, found bool, title *transcriptTitle, err error) {
	var titles titleScan
	err = scanTranscriptBackward(path, func(line []byte) bool {
		if !found {
			record, found = parseTranscriptAssistant(line, sessionID)
		}
		titles.visit(line, sessionID)
		return found && titles.done
	})
	return record, found, titles.result(), err
}

// scanTranscriptBackward calls visit with each complete line of the last
// transcriptTailWindow bytes, newest first, until visit returns true or the
// window's start. A partial first line of the window is never visited.
func scanTranscriptBackward(path string, visit func(line []byte) bool) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	end := info.Size()
	limit := max(0, end-transcriptTailWindow)
	// The window's first line is whole only when the byte before the window
	// ends a line; otherwise it is partial and never visited.
	wholeFirstLine := limit == 0
	if limit > 0 {
		before := make([]byte, 1)
		if _, err := file.ReadAt(before, limit-1); err != nil {
			return err
		}
		wholeFirstLine = before[0] == '\n'
	}
	// pending holds the bytes after the last newline seen so far: the start
	// of a line whose beginning is in an earlier chunk.
	var pending []byte
	// An unterminated last line is still being written: it is discarded up
	// to the newline before it, which may lie several chunks back.
	inPartialTail := false
	for end > limit {
		start := max(limit, end-transcriptChunkSize)
		chunk := make([]byte, end-start)
		if _, err := file.ReadAt(chunk, start); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		data := append(chunk, pending...)
		if end == info.Size() {
			if len(data) > 0 && data[len(data)-1] == '\n' {
				data = data[:len(data)-1]
			} else {
				inPartialTail = true
			}
		}
		if inPartialTail {
			index := bytes.LastIndexByte(data, '\n')
			if index < 0 {
				pending, end = nil, start
				continue
			}
			data, inPartialTail = data[:index], false
		}
		for {
			index := bytes.LastIndexByte(data, '\n')
			if index < 0 && start > limit {
				break // the line continues in an earlier chunk
			}
			if index < 0 && !wholeFirstLine {
				data = nil // its beginning is outside the window
				break
			}
			if visit(data[index+1:]) {
				return nil
			}
			if index < 0 {
				data = nil
				break
			}
			data = data[:index]
		}
		pending = data
		end = start
	}
	return nil
}

// titleScan finds the newest title cluster: Claude appends its title
// records (custom-title, ai-title) together with other metadata records,
// which carry no "uuid", repeatedly through the session (observed on
// 2.1.296; the format is undocumented). The cluster's custom title wins over
// its generated one, as Claude shows it.
type titleScan struct {
	inCluster, done   bool
	custom, generated *string
}

func (scan *titleScan) visit(line []byte, sessionID string) {
	if scan.done {
		return
	}
	metadata := !bytes.Contains(line, []byte(`"uuid":`))
	if !metadata {
		if scan.inCluster {
			scan.done = true
		}
		return
	}
	if !bytes.Contains(line, []byte(`-title"`)) {
		return
	}
	var record struct {
		Type        string `json:"type"`
		SessionID   string `json:"sessionId"`
		CustomTitle string `json:"customTitle"`
		AITitle     string `json:"aiTitle"`
	}
	if json.Unmarshal(line, &record) != nil || record.SessionID != sessionID {
		return
	}
	switch {
	case record.Type == "custom-title" && record.CustomTitle != "" && scan.custom == nil:
		scan.custom, scan.inCluster = &record.CustomTitle, true
	case record.Type == "ai-title" && record.AITitle != "" && scan.generated == nil:
		scan.generated, scan.inCluster = &record.AITitle, true
	}
}

func (scan *titleScan) result() *transcriptTitle {
	switch {
	case scan.custom != nil:
		return &transcriptTitle{Kind: "custom", Text: *scan.custom}
	case scan.generated != nil:
		return &transcriptTitle{Kind: "generated", Text: *scan.generated}
	}
	return nil
}

// parseTranscriptAssistant accepts a main-conversation assistant record of
// the session: its sessionId must match and isSidechain must be present and
// false, so a subagent's or another session's record is never attributed.
func parseTranscriptAssistant(line []byte, sessionID string) (transcriptAssistant, bool) {
	if !bytes.Contains(line, []byte(`"assistant"`)) {
		return transcriptAssistant{}, false
	}
	var record transcriptAssistant
	if json.Unmarshal(line, &record) != nil || record.Type != "assistant" || record.SessionID != sessionID ||
		record.IsSidechain == nil || *record.IsSidechain || record.Timestamp.IsZero() || record.Message.Model == "" {
		return transcriptAssistant{}, false
	}
	return record, true
}

// transcriptRuntime maps a transcript assistant record to runtime items
// dated at the record's time. The context window is not in the transcript
// and is not inferred; a context item is whole, so a newer transcript item
// replaces an older status-line one, window included. Usage without all
// three input counters is unknown, so no context item is made.
func transcriptRuntime(record transcriptAssistant) (connectorchat.RuntimePatch, error) {
	at := record.Timestamp.UTC()
	var patch connectorchat.RuntimePatch
	if record.Version != "" {
		version := record.Version
		patch.Harness = &connectorchat.RuntimeHarness{ID: "claude", Version: &version, ObservedAt: at, Source: transcriptSource}
	}
	patch.Model = &connectorchat.RuntimeModel{ID: record.Message.Model, Effort: record.Effort, ObservedAt: at, Source: transcriptSource}
	var problems []error
	if usage := record.Message.Usage; usage != nil && usage.Input != nil && usage.CacheCreation != nil && usage.CacheRead != nil {
		if used, ok := sumCounters(*usage.Input, *usage.CacheCreation, *usage.CacheRead); ok {
			patch.Context = &connectorchat.RuntimeContext{UsedTokens: used, ObservedAt: at, Source: transcriptSource}
		} else {
			problems = append(problems, errors.New("Claude transcript usage counters are invalid"))
		}
	}
	if record.Cwd != "" {
		patch.Cwd = &connectorchat.RuntimeCwd{Path: record.Cwd, ObservedAt: at, Source: transcriptSource}
	}
	if record.GitBranch != "" {
		patch.Branch = &connectorchat.RuntimeBranch{Name: record.GitBranch, ObservedAt: at, Source: transcriptSource}
	}
	kept, invalid := keepValidItems(patch)
	return kept, errors.Join(append(problems, invalid)...)
}

// sumCounters adds nonnegative token counters, refusing a negative operand
// or an overflowing sum rather than publishing an invented value.
func sumCounters(counters ...int64) (int64, bool) {
	var sum int64
	for _, counter := range counters {
		if counter < 0 || sum > math.MaxInt64-counter {
			return 0, false
		}
		sum += counter
	}
	return sum, true
}

// recordTranscriptRuntime merges the transcript's last runtime items into
// the session's runtime record. No transcript or no assistant record yet
// records nothing.
func recordTranscriptRuntime(directory, sessionID, transcriptPath string) (*transcriptTitle, error) {
	if transcriptPath == "" {
		return nil, nil
	}
	record, found, title, err := scanTranscript(transcriptPath, sessionID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !found {
		return title, nil
	}
	patch, problems := transcriptRuntime(record)
	if err := recordHookRuntime(directory, sessionID, patch); err != nil {
		return title, errors.Join(problems, err)
	}
	return title, problems
}
