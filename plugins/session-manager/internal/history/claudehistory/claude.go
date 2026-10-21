// Package claudehistory reads a Claude Code session transcript (a JSONL file
// the harness appends to) and describes it as native turns. It reads from the
// end of the file in blocks, so the cost of a page follows the size of the
// turns on it, not the size of the file.
//
// What the reader relies on, and what it does not:
//   - Records are ordered by file position only. Timestamps and parent links
//     are not an order (the file is a tree and timestamps run backwards).
//   - A line that does not parse is skipped (the harness leaves torn lines
//     after a restart). An unterminated last line is never read: it may still
//     be written.
//   - The transcript has no result or terminal record, so a turn never has a
//     native terminal value, and its end is derived.
package claudehistory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
)

const (
	// blockBytes is the size of one backward read.
	blockBytes = 256 << 10
	// noteDerivedBoundary labels an end time taken from the last record of a
	// turn, because the transcript has no end record.
	noteDerivedBoundary = "derived_boundary"
	// interruptPrefix starts the user record Claude writes for an interrupt.
	interruptPrefix = "[Request interrupted by user"
	// attachmentProbe is looked for near the start of a line to skip the
	// large attachment records without parsing them.
	attachmentProbe = `"attachment":{`
)

// Reader reads Claude session transcripts under one configuration directory.
type Reader struct {
	configDir func() string
	// wrap lets a test observe the reads; nil in production.
	wrap func(io.ReaderAt) io.ReaderAt
	// onScan, when set by a test, is called once for every backward scan of a transcript.
	onScan func()
}

var _ history.Reader = (*Reader)(nil)

// New returns a reader. configDir gives the directory Claude was launched with
// (CLAUDE_CONFIG_DIR, or ~/.claude), looked up at every call.
func New(configDir func() string) *Reader { return &Reader{configDir: configDir} }

// ---- records ---------------------------------------------------------------

type record struct {
	Type         string          `json:"type"`
	UUID         string          `json:"uuid"`
	Timestamp    string          `json:"timestamp"`
	IsSidechain  bool            `json:"isSidechain"`
	PromptSource string          `json:"promptSource"`
	TurnPosition json.RawMessage `json:"turnPosition"`
	IsAPIError   bool            `json:"isApiErrorMessage"`
	Error        json.RawMessage `json:"error"`
	Message      json.RawMessage `json:"message"`

	// Filled by decode for user and assistant records.
	content    []block
	contentStr string
	isString   bool
	model      string
	stop       string
	at         *time.Time
	offset     int64
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (r *record) turnStart() bool {
	if r.Type != "user" || r.IsSidechain {
		return false
	}
	p := bytes.TrimSpace(r.TurnPosition)
	return len(p) > 0 && string(p) != "null"
}

// parseLine returns the record of a line. valid is false when the line is not
// JSON (torn). A nil record with valid true is a record kind that is not part
// of a conversation.
func parseLine(line []byte, offset int64) (rec *record, valid bool) {
	head := line
	if len(head) > 320 {
		head = head[:320]
	}
	if bytes.Contains(head, []byte(attachmentProbe)) && json.Valid(line) {
		return nil, true
	}
	var r record
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, false
	}
	if r.IsSidechain || (r.Type != "user" && r.Type != "assistant") {
		return nil, true
	}
	var m struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		Model      string          `json:"model"`
		StopReason *string         `json:"stop_reason"`
	}
	if err := json.Unmarshal(r.Message, &m); err != nil {
		return nil, true
	}
	r.model = m.Model
	if m.StopReason != nil {
		r.stop = *m.StopReason
	}
	c := bytes.TrimSpace(m.Content)
	switch {
	case len(c) > 0 && c[0] == '"':
		if err := json.Unmarshal(c, &r.contentStr); err != nil {
			return nil, true
		}
		r.isString = true
	case len(c) > 0 && c[0] == '[':
		if err := json.Unmarshal(c, &r.content); err != nil {
			return nil, true
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, r.Timestamp); err == nil {
		r.at = &t
	}
	r.offset = offset
	return &r, true
}

// ---- backward line scanner ---------------------------------------------------

type scanner struct {
	r       io.ReaderAt
	data    []byte // bytes [start, start+len(data)) of the file
	start   int64
	aligned bool // data ends right after a newline (or is empty at the file start)
	// dropped is the unterminated tail that was left unread (first page only).
	dropped []byte
	// noLine is set when the file holds no terminated line at all.
	noLine bool
}

// newScanner scans lines that end before end. When aligned is false the end is
// the file size, and anything after the last newline is set aside.
func newScanner(r io.ReaderAt, end int64, aligned bool) *scanner {
	return &scanner{r: r, start: end, aligned: aligned}
}

func (s *scanner) more() error {
	n := int64(blockBytes)
	if l := int64(len(s.data)); l > n {
		n = l
	}
	if n > s.start {
		n = s.start
	}
	buf := make([]byte, n+int64(len(s.data)))
	if _, err := s.r.ReadAt(buf[:n], s.start-n); err != nil {
		return err
	}
	copy(buf[n:], s.data)
	s.data = buf
	s.start -= n
	return nil
}

// next returns the previous line (without its newline) and its offset.
func (s *scanner) next(ctx context.Context) (line []byte, offset int64, ok bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		if !s.aligned {
			if i := bytes.LastIndexByte(s.data, '\n'); i >= 0 {
				s.dropped = s.data[i+1:]
				s.data = s.data[:i+1]
				s.aligned = true
				continue
			}
			if s.start == 0 {
				s.dropped, s.data, s.aligned, s.noLine = s.data, nil, true, true
				return nil, 0, false, nil
			}
			if err := s.more(); err != nil {
				return nil, 0, false, err
			}
			continue
		}
		if len(s.data) == 0 {
			if s.start == 0 {
				return nil, 0, false, nil
			}
			if err := s.more(); err != nil {
				return nil, 0, false, err
			}
			continue
		}
		body := s.data[:len(s.data)-1]
		if i := bytes.LastIndexByte(body, '\n'); i >= 0 {
			line, offset = body[i+1:], s.start+int64(i)+1
			s.data = s.data[:i+1]
			return line, offset, true, nil
		}
		if s.start == 0 {
			line, offset = body, 0
			s.data = nil
			return line, offset, true, nil
		}
		if err := s.more(); err != nil {
			return nil, 0, false, err
		}
	}
}

// ---- opening -----------------------------------------------------------------

type openFile struct {
	r    io.ReaderAt
	size int64
	file *os.File
	// onScan is the reader's scan hook, nil in production.
	onScan func()
}

func (o *openFile) close() { _ = o.file.Close() }

func unavailable(code, summary string) *history.Unavailable {
	return &history.Unavailable{Code: code, Summary: summary}
}

// locate finds the session file. When the same session id is under several
// project directories the most recently written file is used.
func (r *Reader) locate(sessionID string) (string, *history.Unavailable) {
	if r.configDir == nil {
		return "", unavailable(history.FileMissing, "the Claude configuration directory is not known")
	}
	dir := r.configDir()
	if dir == "" {
		return "", unavailable(history.FileMissing, "the Claude configuration directory is not known")
	}
	if sessionID == "" || strings.ContainsAny(sessionID, `/\*?[]`) || sessionID == "." || sessionID == ".." {
		return "", unavailable(history.FileMissing, "the Claude session id is not usable")
	}
	matches, err := filepath.Glob(filepath.Join(dir, "projects", "*", sessionID+".jsonl"))
	if err != nil {
		return "", unavailable(history.ReadFailed, "searching for the Claude session file failed: "+err.Error())
	}
	var best string
	var bestTime time.Time
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if best == "" || st.ModTime().After(bestTime) {
			best, bestTime = m, st.ModTime()
		}
	}
	if best == "" {
		return "", unavailable(history.FileMissing, "the Claude session file is not under "+filepath.Join(dir, "projects"))
	}
	return best, nil
}

func (r *Reader) open(t history.Target) (*openFile, *history.Unavailable) {
	path, un := r.locate(t.NativeSessionID)
	if un != nil {
		return nil, un
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, unavailable(history.FileMissing, "the Claude session file is gone")
		}
		return nil, unavailable(history.ReadFailed, "opening the Claude session file failed: "+err.Error())
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, unavailable(history.ReadFailed, "reading the Claude session file failed: "+err.Error())
	}
	var ra io.ReaderAt = f
	if r.wrap != nil {
		ra = r.wrap(f)
	}
	return &openFile{r: ra, size: st.Size(), file: f, onScan: r.onScan}, nil
}

func readFailed(err error) *history.Unavailable {
	return unavailable(history.ReadFailed, "reading the Claude session file failed: "+err.Error())
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ---- Page --------------------------------------------------------------------

// Page returns up to limit turns, newest first. The cursor is the byte offset
// of the oldest turn already returned; the next page holds the turns before it.
func (r *Reader) Page(ctx context.Context, target history.Target, cursor string, limit, previewBytes int) (history.Page, error) {
	if limit <= 0 {
		limit = history.DefaultPageTurns
	}
	if limit > history.MaxPageTurns {
		limit = history.MaxPageTurns
	}
	var end int64 = -1
	if cursor != "" {
		v, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || v <= 0 {
			return history.Page{}, history.ErrBadCursor
		}
		end = v
	}
	f, un := r.open(target)
	if un != nil {
		return history.Page{Unavailable: un}, nil
	}
	defer f.close()

	aligned := end >= 0
	if aligned {
		if end > f.size {
			return history.Page{}, history.ErrBadCursor
		}
		var nl [1]byte
		if _, err := f.r.ReadAt(nl[:], end-1); err != nil || nl[0] != '\n' {
			return history.Page{}, history.ErrBadCursor
		}
	} else {
		end = f.size
	}

	sc := newScanner(f.r, end, aligned)
	var turns []history.Turn
	var group []*record // newest first
	var oldest int64
	more := false
	for {
		line, off, ok, err := sc.next(ctx)
		if err != nil {
			if isContextErr(err) {
				return history.Page{}, err
			}
			return history.Page{Unavailable: readFailed(err)}, nil
		}
		if !ok {
			break
		}
		if len(turns) == limit {
			// Only the existence of an older turn matters now.
			if bytes.Contains(line, []byte(`"turnPosition"`)) {
				if rec, _ := parseLine(line, off); rec != nil && rec.turnStart() {
					more = true
					break
				}
			}
			continue
		}
		rec, _ := parseLine(line, off)
		if rec == nil {
			continue
		}
		group = append(group, rec)
		if rec.turnStart() {
			turns = append(turns, buildTurn(reversed(group), len(turns) == 0 && !aligned, previewBytes))
			oldest = off
			group = group[:0]
		}
	}
	if sc.noLine && f.size > 0 {
		return history.Page{Unavailable: unavailable(history.ReadFailed, "the first record of the Claude session file is still being written")}, nil
	}
	page := history.Page{Turns: turns}
	if more {
		page.NextCursor = strconv.FormatInt(oldest, 10)
	}
	return page, nil
}

func reversed(in []*record) []*record {
	out := make([]*record, len(in))
	for i, r := range in {
		out[len(in)-1-i] = r
	}
	return out
}

// ---- turn building -------------------------------------------------------------

// toolRef links a tool call to its item.
type toolRef struct{ item int }

// buildTurn describes the records of one turn, in file order, the first being
// the turn's user record. last is true when the records run to the end of the
// file.
//
// Rules:
//   - Running: only the last turn can be running, and it is when the final
//     conversation record is a user record that is not an interrupt (a prompt
//     or a tool result with no assistant after it), or an assistant record
//     whose stop reason is tool_use or missing. A transcript left by a killed
//     process therefore reads as running until a later turn is written.
//   - Tool calls with no result are "running" in a running turn and "unknown"
//     in any other.
//   - Empty reply: the turn has no text, tool call, error or interruption, and
//     its last assistant record (not a synthetic one) ended with end_turn. It
//     is labelled derived, since Claude records no empty reply of its own. A
//     turn with no assistant record at all is not labelled: nothing says it
//     ended as an empty reply rather than was cut short.
//   - The end time is the timestamp of the last record of a turn that is not
//     running, and is labelled derived_boundary.
func buildTurn(recs []*record, last bool, previewBytes int) history.Turn {
	first := recs[0]
	turn := history.Turn{
		Key:       first.UUID,
		Inputs:    []history.Input{{Keys: []string{first.UUID}, At: first.at, Self: first.PromptSource == "system"}},
		StartedAt: first.at,
	}
	ex := func(s string) *history.Excerpt { e := history.NewExcerpt(s, previewBytes); return &e }

	var (
		items      []history.Item
		tools      = map[string]toolRef{}
		hasContent bool // text, tool call, error or interruption
		lastStop   string
		sawAsst    bool
		lastAt     *time.Time
		lastAsstAt *time.Time
	)
	items = append(items, history.Item{ID: first.UUID, Kind: history.KindPrompt, At: first.at, Text: ex(userText(first))})

	for i, rec := range recs {
		if i > 0 {
			lastAt = rec.at
		}
		switch rec.Type {
		case "user":
			if i == 0 {
				continue
			}
			text := userText(rec)
			for _, b := range rec.content {
				if b.Type != "tool_result" {
					continue
				}
				ref, ok := tools[b.ToolUseID]
				if !ok {
					continue
				}
				res := toolResultText(b.Content)
				items[ref.item].Tool.Result = ex(res)
				if b.IsError {
					items[ref.item].Tool.Status = "failed"
				} else {
					items[ref.item].Tool.Status = "completed"
				}
			}
			if isInterrupt(rec) {
				hasContent = true
				items = append(items, history.Item{ID: rec.UUID, Kind: history.KindCancelled, At: rec.at, Text: ex(text)})
			}
		case "assistant":
			if rec.IsAPIError {
				text := assistantText(rec)
				if text == "" {
					text = errorValue(rec.Error)
				}
				hasContent = true
				sawAsst, lastStop, lastAsstAt = true, rec.stop, rec.at
				items = append(items, history.Item{ID: rec.UUID, Kind: history.KindError, At: rec.at, Text: ex(text)})
				continue
			}
			if rec.model == "<synthetic>" {
				continue
			}
			sawAsst, lastStop, lastAsstAt = true, rec.stop, rec.at
			for bi, b := range rec.content {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) == "" {
						continue
					}
					hasContent = true
					items = append(items, history.Item{ID: rec.UUID + "#" + strconv.Itoa(bi), Kind: history.KindAssistant, At: rec.at, Text: ex(b.Text)})
				case "tool_use":
					hasContent = true
					id := "tool:" + b.ID
					if b.ID == "" {
						id = rec.UUID + "#" + strconv.Itoa(bi)
					}
					args := string(b.Input)
					it := history.Item{ID: id, Kind: history.KindTool, At: rec.at, Tool: &history.Tool{Name: b.Name, Status: "unknown"}}
					if len(bytes.TrimSpace(b.Input)) > 0 {
						it.Tool.Arguments = ex(args)
					}
					items = append(items, it)
					if b.ID != "" {
						tools[b.ID] = toolRef{item: len(items) - 1}
					}
				}
			}
		}
	}

	if last {
		turn.Running = tailRunning(recs)
	}
	if turn.Running {
		for _, ref := range tools {
			if t := items[ref.item].Tool; t.Result == nil && t.Status == "unknown" {
				t.Status = "running"
			}
		}
	}
	if !turn.Running && !hasContent && sawAsst && lastStop == "end_turn" {
		items = append(items, history.Item{ID: "empty:" + first.UUID, Kind: history.KindEmptyReply, At: lastAsstAt, Derived: true})
	}
	if !turn.Running && len(recs) > 1 && lastAt != nil {
		turn.EndedAt = lastAt
		turn.Notes = append(turn.Notes, noteDerivedBoundary)
	}
	turn.Items = items
	return turn
}

// tailRunning applies the running rule to the records of the file's last turn.
func tailRunning(recs []*record) bool {
	for i := len(recs) - 1; i >= 0; i-- {
		rec := recs[i]
		switch rec.Type {
		case "user":
			return !(i > 0 && isInterrupt(rec))
		case "assistant":
			if rec.IsAPIError {
				return false
			}
			if rec.model == "<synthetic>" {
				continue
			}
			return rec.stop == "" || rec.stop == "tool_use"
		}
	}
	return false
}

func isInterrupt(rec *record) bool {
	if rec.isString {
		return strings.HasPrefix(rec.contentStr, interruptPrefix)
	}
	for _, b := range rec.content {
		if b.Type == "text" && strings.HasPrefix(b.Text, interruptPrefix) {
			return true
		}
	}
	return false
}

func userText(rec *record) string {
	if rec.isString {
		return rec.contentStr
	}
	return joinText(rec.content)
}

func assistantText(rec *record) string { return joinText(rec.content) }

func joinText(blocks []block) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// toolResultText gives the text of a tool_result content: a string, or a list
// of blocks of which only text is shown.
func toolResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		} else if b.Type != "" {
			parts = append(parts, "["+b.Type+"]")
		}
	}
	return strings.Join(parts, "\n")
}

func errorValue(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// ---- finding a turn -------------------------------------------------------------

// queueOperation is the record Claude writes when a queued command leaves the queue. A command that arrives while a
// turn is running and is taken into that turn is removed with the reason absorbed_mid_turn; it never gets a user
// record of its own.
type queueOperation struct {
	Type        string `json:"type"`
	Operation   string `json:"operation"`
	Reason      string `json:"reason"`
	CommandUUID string `json:"commandUuid"`
}

const absorbedMidTurn = "absorbed_mid_turn"

// absorbsKey reports whether a line is the queue-operation that absorbed the command with this uuid into a running turn.
func absorbsKey(line []byte, key string) bool {
	if !bytes.Contains(line, []byte(`"queue-operation"`)) {
		return false
	}
	var op queueOperation
	return json.Unmarshal(line, &op) == nil && op.Type == "queue-operation" && op.Operation == "remove" && op.Reason == absorbedMidTurn && op.CommandUUID == key
}

// turnStartResult is what a backward scan found for one key.
type turnStartResult struct {
	rec *record
	// absorbed is true when rec is the turn that took the command into itself, not a turn started by the key.
	absorbed bool
	// torn and dropped report an unparseable line, or a line too long to keep, that holds the key.
	torn, dropped bool
}

// findTurnStarts scans the transcript backward once for all keys. For each key it finds the user record with that uuid.
// When a key has no user record but a queue-operation absorbed it into a running turn, the turn whose span holds that
// operation is returned instead, with absorbed set. since, when set, ends the scan at the first turn start older than it
// (checked after the line itself), except that an absorbing turn is always reached, however long it has run.
func findTurnStarts(ctx context.Context, f *openFile, keys []string, since time.Time) (map[string]*turnStartResult, error) {
	if f.onScan != nil {
		f.onScan()
	}
	sc := newScanner(f.r, f.size, false)
	type state struct {
		kb       []byte
		result   turnStartResult
		absorbed bool    // the absorbing queue-operation has been seen
		holder   *record // the nearest turn start before it
		done     bool
	}
	states := make(map[string]*state, len(keys))
	for _, key := range keys {
		if key != "" {
			states[key] = &state{kb: []byte(key)}
		}
	}
	remaining := len(states)
	for remaining > 0 {
		line, off, ok, err := sc.next(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		for key, st := range states {
			if st.done || !bytes.Contains(line, st.kb) {
				continue
			}
			r, valid := parseLine(line, off)
			if !valid {
				st.result.torn = true
			} else if r != nil && r.turnStart() && r.UUID == key {
				st.result.rec, st.result.absorbed, st.done = r, false, true
				remaining--
				continue
			}
			if !st.absorbed && absorbsKey(line, key) {
				st.absorbed = true
			}
		}
		if !bytes.Contains(line, []byte(`"turnPosition"`)) {
			continue
		}
		r, _ := parseLine(line, off)
		if r == nil || !r.turnStart() {
			continue
		}
		for _, st := range states {
			// The nearest turn start before the absorbing operation holds it. A user record of the key itself may still lie
			// further back, and it takes precedence, so the scan goes on until that, the start of the file, or the since
			// bound.
			if !st.done && st.absorbed && st.holder == nil {
				st.holder = r
			}
		}
		if !since.IsZero() && r.at != nil && r.at.Before(since) {
			break
		}
	}
	results := make(map[string]*turnStartResult, len(states))
	for key, st := range states {
		result := st.result
		switch {
		case st.done:
		case st.holder != nil && !result.torn:
			result.rec, result.absorbed = st.holder, true
		default:
			result.dropped = bytes.Contains(sc.dropped, st.kb)
		}
		results[key] = &result
	}
	return results, nil
}

// findTurnStart is findTurnStarts for one key.
func findTurnStart(ctx context.Context, f *openFile, key string, since time.Time) (rec *record, absorbed bool, tornKey bool, droppedKey bool, err error) {
	results, err := findTurnStarts(ctx, f, []string{key}, since)
	if err != nil {
		return nil, false, false, false, err
	}
	result := results[key]
	if result == nil {
		return nil, false, false, false, nil
	}
	return result.rec, result.absorbed, result.torn, result.dropped, nil
}

// readTurnFrom reads the turn whose user record starts at offset, forward to
// the next turn start or the last terminated line.
func readTurnFrom(ctx context.Context, f *openFile, offset int64, previewBytes int) (history.Turn, error) {
	br := bufio.NewReaderSize(io.NewSectionReader(f.r, offset, f.size-offset), blockBytes)
	var recs []*record
	pos := offset
	reachedEnd := true
	for {
		if err := ctx.Err(); err != nil {
			return history.Turn{}, err
		}
		line, err := br.ReadBytes('\n')
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return history.Turn{}, err
			}
			break // an unterminated last line is ignored
		}
		lineOff := pos
		pos += int64(len(line))
		rec, _ := parseLine(bytes.TrimSuffix(line, []byte("\n")), lineOff)
		if rec == nil {
			continue
		}
		if rec.turnStart() && len(recs) > 0 {
			reachedEnd = false
			break
		}
		recs = append(recs, rec)
	}
	if len(recs) == 0 || !recs[0].turnStart() {
		return history.Turn{}, history.ErrItemNotFound
	}
	return buildTurn(recs, reachedEnd, previewBytes), nil
}

// Item returns one item whole. A budget of zero or less sets no bound.
func (r *Reader) Item(ctx context.Context, target history.Target, turnKey, itemID string, budget int64) (history.Item, error) {
	f, un := r.open(target)
	if un != nil {
		return history.Item{}, history.UnavailableError{Unavailable: *un}
	}
	defer f.close()
	start, _, _, _, err := findTurnStart(ctx, f, turnKey, time.Time{})
	if err != nil {
		return history.Item{}, err
	}
	if start == nil {
		return history.Item{}, history.ErrItemNotFound
	}
	turn, err := readTurnFrom(ctx, f, start.offset, math.MaxInt32)
	if err != nil {
		return history.Item{}, err
	}
	for _, it := range turn.Items {
		if it.ID != itemID {
			continue
		}
		if size := itemBytes(it); budget > 0 && size > budget {
			return history.Item{}, history.ItemTooLarge{Bytes: size, Budget: budget}
		}
		return it, nil
	}
	return history.Item{}, history.ErrItemNotFound
}

func itemBytes(it history.Item) int64 {
	var n int64
	if it.Text != nil {
		n += it.Text.Bytes
	}
	if it.Tool != nil {
		if it.Tool.Arguments != nil {
			n += it.Tool.Arguments.Bytes
		}
		if it.Tool.Result != nil {
			n += it.Tool.Result.Bytes
		}
	}
	return n
}

// Find looks for the turn whose user record has this uuid, scanning back from
// the end of the file until the key is found or the turns are older than since.
// Not found is reported only when that range was read without an unreadable
// line that holds the key.
func (r *Reader) Find(ctx context.Context, target history.Target, key string, since time.Time) (history.Finding, error) {
	if key == "" {
		return history.Finding{}, nil
	}
	found, err := r.FindMany(ctx, target, []string{key}, since)
	return found[key], err
}

// FindMany is Find for several keys of one session: the transcript is scanned once, whatever the number of keys.
func (r *Reader) FindMany(ctx context.Context, target history.Target, keys []string, since time.Time) (map[string]history.Finding, error) {
	out := make(map[string]history.Finding, len(keys))
	f, un := r.open(target)
	if un != nil {
		for _, key := range keys {
			out[key] = history.Finding{Unavailable: un}
		}
		return out, nil
	}
	defer f.close()
	starts, err := findTurnStarts(ctx, f, keys, since)
	if err != nil {
		if isContextErr(err) {
			return nil, err
		}
		for _, key := range keys {
			out[key] = history.Finding{Unavailable: readFailed(err)}
		}
		return out, nil
	}
	// Several keys absorbed into one turn share one read of it.
	type read struct {
		turn history.Turn
		err  error
	}
	reads := map[int64]read{}
	for _, key := range keys {
		if key == "" {
			out[key] = history.Finding{}
			continue
		}
		start := starts[key]
		if start == nil || start.rec == nil {
			if start != nil && (start.torn || start.dropped) {
				out[key] = history.Finding{Unavailable: unavailable(history.ReadFailed, "an unreadable record of the Claude session file mentions the key")}
			} else {
				out[key] = history.Finding{}
			}
			continue
		}
		cached, ok := reads[start.rec.offset]
		if !ok {
			cached.turn, cached.err = readTurnFrom(ctx, f, start.rec.offset, 1)
			reads[start.rec.offset] = cached
		}
		if cached.err != nil {
			if isContextErr(cached.err) {
				return nil, cached.err
			}
			out[key] = history.Finding{Unavailable: readFailed(cached.err)}
			continue
		}
		finding := history.Finding{Found: true, Ended: !cached.turn.Running, EndedAt: cached.turn.EndedAt}
		if start.absorbed {
			finding.AbsorbedInto = start.rec.UUID
		}
		out[key] = finding
	}
	return out, nil
}
