// Package copilothistory reads a Copilot session's native history from the
// session's events.jsonl file.
//
// The file is read backwards from its end in blocks, so a page costs the bytes
// of the newest turns, never the whole file. The ACP session/load replay is
// not used here: it is unpaged and omits empty replies, so it is out of scope
// for this reader.
//
// Grouping. One user.message record starts one interaction, and one
// interaction is one history.Turn (Turn.Key is its interactionId). Records
// that carry no interactionId (abort, session.error, tool.execution_start,
// assistant.turn_end) belong to the interaction they follow in the file, so
// every record is attributed by file position: the records from one
// user.message up to the next one. Records before the first user.message are
// not part of any turn.
//
// Running. The file keeps no terminal value. A turn is Running when it is the
// newest interaction in the file and has not ended; it ends at its first
// assistant.message with phase final_answer, abort, or session.error. An
// older interaction with no such record is not Running (a newer one began, so
// the harness is no longer working on it); it has no EndedAt. A tool call
// with no tool.execution_complete is "running" only while its turn is
// Running, and "unknown" otherwise (an aborted tool never gets a completion).
//
// A reader may meet a file that is still being written: an unterminated last
// line is ignored, and a line that does not parse is skipped.
package copilothistory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
)

const (
	cursorPrefix = "cp1:"
	blockSize    = 64 << 10
)

var (
	wakeMarker   = regexp.MustCompile(`(?m)^\[Teamup input (inp_[0-9a-z]{26})\b`)
	directMarker = regexp.MustCompile(`(?m)^\[Teamup direct message (chat_[0-9a-z]{26}) from\b`)
	// onboardingMarker heads the onboarding prompt the manager submits. Its
	// token is the onboarding correlation the turn record is keyed by.
	onboardingMarker = regexp.MustCompile(`(?m)^\[Teamup onboarding (teamup-copilot-onboarding:cmd_[A-Za-z0-9_-]{1,128})\]`)
)

// Reader implements history.Reader over Copilot's session-state directory.
type Reader struct {
	home func() string
	// wrap lets a test observe how many bytes a read touches.
	wrap func(io.ReaderAt) io.ReaderAt
}

var _ history.Reader = (*Reader)(nil)

// New returns a reader. home returns the Copilot home directory the manager's
// environment defines (COPILOT_HOME, or ~/.copilot).
func New(home func() string) *Reader { return &Reader{home: home} }

// ---- file access ----

type source struct {
	ra   io.ReaderAt
	size int64
	file *os.File
}

func (s *source) close() { _ = s.file.Close() }

// open returns the source for the target, or an Unavailable when the file
// cannot be shown.
func (r *Reader) open(target history.Target) (*source, *history.Unavailable) {
	id := target.NativeSessionID
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return nil, &history.Unavailable{Code: history.ReadFailed, Summary: "the native session ID is not a valid Copilot session ID"}
	}
	path := filepath.Join(r.home(), "session-state", id, "events.jsonl")
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &history.Unavailable{Code: history.FileMissing, Summary: "the Copilot history file for this session is not there"}
		}
		return nil, &history.Unavailable{Code: history.ReadFailed, Summary: "the Copilot history file cannot be opened: " + err.Error()}
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, &history.Unavailable{Code: history.ReadFailed, Summary: "the Copilot history file cannot be read: " + err.Error()}
	}
	var ra io.ReaderAt = f
	if r.wrap != nil {
		ra = r.wrap(ra)
	}
	return &source{ra: ra, size: st.Size(), file: f}, nil
}

func readAt(ra io.ReaderAt, off int64, n int) ([]byte, error) {
	buf := make([]byte, n)
	got, err := ra.ReadAt(buf, off)
	if err == io.EOF && got == n {
		err = nil
	}
	return buf[:got], err
}

// lastLineEnd returns the offset just after the last newline below size, so
// an unterminated last line is left out.
func lastLineEnd(ra io.ReaderAt, size int64) (int64, error) {
	pos := size
	for pos > 0 {
		step := int64(blockSize)
		if step > pos {
			step = pos
		}
		pos -= step
		b, err := readAt(ra, pos, int(step))
		if err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			return pos + int64(i) + 1, nil
		}
	}
	return 0, nil
}

// backward yields the complete lines that end before a line boundary, last
// line first.
type backward struct {
	ra  io.ReaderAt
	pos int64  // start of the bytes held in buf
	buf []byte // bytes [pos, end); end is just after a newline, or 0
}

func newBackward(ra io.ReaderAt, end int64) *backward {
	return &backward{ra: ra, pos: end}
}

// next returns the previous line (without its newline) and its offset.
// ok is false at the start of the file.
func (b *backward) next() (line []byte, off int64, ok bool, err error) {
	for {
		if n := len(b.buf); n > 0 {
			if i := bytes.LastIndexByte(b.buf[:n-1], '\n'); i >= 0 {
				line, off = b.buf[i+1:n-1], b.pos+int64(i)+1
				b.buf = b.buf[:i+1]
				return line, off, true, nil
			}
			if b.pos == 0 {
				line, off = b.buf[:n-1], 0
				b.buf = nil
				return line, off, true, nil
			}
		} else if b.pos == 0 {
			return nil, 0, false, nil
		}
		step := int64(blockSize)
		if l := int64(len(b.buf)); l > step {
			step = l // a long line: read geometrically larger blocks
		}
		if step > b.pos {
			step = b.pos
		}
		chunk, rerr := readAt(b.ra, b.pos-step, int(step))
		if rerr != nil {
			return nil, 0, false, rerr
		}
		nb := make([]byte, len(chunk)+len(b.buf))
		copy(nb, chunk)
		copy(nb[len(chunk):], b.buf)
		b.pos -= step
		b.buf = nb
	}
}

// ---- records ----

const (
	typeUser      = "user.message"
	typeAssistant = "assistant.message"
	typeToolStart = "tool.execution_start"
	typeToolDone  = "tool.execution_complete"
	typeAbort     = "abort"
	typeError     = "session.error"
	typeTurnEnd   = "assistant.turn_end"
)

func wanted(t string) bool {
	switch t {
	case typeUser, typeAssistant, typeToolStart, typeToolDone, typeAbort, typeError, typeTurnEnd:
		return true
	}
	return false
}

var typeProbe = []byte(`{"type":"`)

// lineType reads a record's type; Copilot writes it first, so the common case
// is a prefix check and no JSON parse.
func lineType(line []byte) string {
	if bytes.HasPrefix(line, typeProbe) {
		rest := line[len(typeProbe):]
		if i := bytes.IndexByte(rest, '"'); i >= 0 {
			return string(rest[:i])
		}
	}
	var h struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &h) != nil {
		return ""
	}
	return h.Type
}

type event struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type userData struct {
	Content       string `json:"content"`
	MessageID     string `json:"messageId"`
	InteractionID string `json:"interactionId"`
}

type assistantData struct {
	MessageID    string            `json:"messageId"`
	Content      string            `json:"content"`
	ToolRequests []json.RawMessage `json:"toolRequests"`
	Phase        string            `json:"phase"`
}

type toolStartData struct {
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Arguments  json.RawMessage `json:"arguments"`
}

type toolDoneData struct {
	ToolCallID string `json:"toolCallId"`
	Success    *bool  `json:"success"`
	Result     *struct {
		Content string `json:"content"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	ShellExecution *struct {
		ExitCode *int `json:"exitCode"`
	} `json:"shellExecution"`
}

type abortData struct {
	Reason string `json:"reason"`
}

type errorData struct {
	Message   string `json:"message"`
	ErrorType string `json:"errorType"`
}

func parseTime(s string) *time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &t
}

// segment is one interaction's raw records, oldest first; the first is its
// user.message.
type segment struct {
	start, end int64
	lines      [][]byte
	newest     bool // the last interaction in the file
}

// segments walks the interactions of the file below end, newest first.
type segments struct {
	ctx     context.Context
	bw      *backward
	end     int64
	newest  bool
	pending [][]byte // records of the interaction being collected, newest first
}

func newSegments(ctx context.Context, src *source, end int64, newest bool) *segments {
	return &segments{ctx: ctx, bw: newBackward(src.ra, end), end: end, newest: newest}
}

// next returns the next older interaction. ok is false when there is none.
func (s *segments) next() (seg segment, ok bool, err error) {
	for {
		if err := s.ctx.Err(); err != nil {
			return segment{}, false, err
		}
		line, off, more, err := s.bw.next()
		if err != nil {
			return segment{}, false, err
		}
		if !more {
			s.pending = nil // records before the first user.message
			return segment{}, false, nil
		}
		t := lineType(line)
		if !wanted(t) {
			continue
		}
		s.pending = append(s.pending, line)
		if t != typeUser {
			continue
		}
		lines := make([][]byte, len(s.pending))
		for i, l := range s.pending {
			lines[len(lines)-1-i] = l
		}
		seg = segment{start: off, end: s.end, lines: lines, newest: s.newest}
		s.pending, s.end, s.newest = nil, off, false
		return seg, true, nil
	}
}

// ---- building turns ----

func markers(content string) []string {
	var keys []string
	for _, m := range wakeMarker.FindAllStringSubmatch(content, -1) {
		keys = append(keys, m[1])
	}
	for _, m := range directMarker.FindAllStringSubmatch(content, -1) {
		keys = append(keys, m[1])
	}
	for _, m := range onboardingMarker.FindAllStringSubmatch(content, -1) {
		keys = append(keys, m[1])
	}
	return keys
}

// userOf parses the segment's opening user.message.
func userOf(seg segment) (ev event, ud userData, ok bool) {
	if len(seg.lines) == 0 || json.Unmarshal(seg.lines[0], &ev) != nil || ev.Type != typeUser {
		return event{}, userData{}, false
	}
	if json.Unmarshal(ev.Data, &ud) != nil {
		return event{}, userData{}, false
	}
	return ev, ud, true
}

func keysOf(ud userData) []string {
	keys := markers(ud.Content)
	if ud.MessageID != "" {
		keys = append(keys, ud.MessageID)
	}
	return keys
}

func compactJSON(raw json.RawMessage) *string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		s := string(raw)
		return &s
	}
	s := b.String()
	return &s
}

func excerpt(text string, limit int) *history.Excerpt {
	e := history.NewExcerpt(text, limit)
	return &e
}

// buildTurn turns a segment into a history.Turn; item text is cut at preview
// bytes. A segment whose user.message does not parse gives ok false.
func buildTurn(seg segment, preview int) (history.Turn, bool) {
	uev, ud, ok := userOf(seg)
	if !ok || ud.InteractionID == "" {
		return history.Turn{}, false
	}
	started := parseTime(uev.Timestamp)
	turn := history.Turn{
		Key:          ud.InteractionID,
		NativeTurnID: ud.MessageID,
		Inputs:       []history.Input{{Keys: keysOf(ud), At: started}},
		StartedAt:    started,
	}
	promptID := ud.MessageID
	if promptID == "" {
		promptID = uev.ID
	}
	turn.Items = append(turn.Items, history.Item{ID: promptID, Kind: history.KindPrompt, At: started, Text: excerpt(ud.Content, preview)})

	var ended bool
	end := func(at *time.Time) {
		if !ended {
			ended, turn.EndedAt = true, at
		}
	}
	toolAt := map[string]int{}
	for _, line := range seg.lines[1:] {
		var ev event
		if json.Unmarshal(line, &ev) != nil {
			continue // a line that does not parse is skipped
		}
		at := parseTime(ev.Timestamp)
		switch ev.Type {
		case typeAssistant:
			var d assistantData
			if json.Unmarshal(ev.Data, &d) != nil {
				continue
			}
			id := d.MessageID
			if id == "" {
				id = ev.ID
			}
			switch {
			case d.Content != "":
				turn.Items = append(turn.Items, history.Item{ID: id, Kind: history.KindAssistant, At: at, Text: excerpt(d.Content, preview)})
			case len(d.ToolRequests) == 0 && d.Phase == "final_answer":
				turn.Items = append(turn.Items, history.Item{ID: id, Kind: history.KindEmptyReply, At: at})
			}
			if d.Phase == "final_answer" {
				end(at)
			}
		case typeToolStart:
			var d toolStartData
			if json.Unmarshal(ev.Data, &d) != nil || d.ToolCallID == "" {
				continue
			}
			tool := &history.Tool{Name: d.ToolName, Status: "running"}
			if a := compactJSON(d.Arguments); a != nil {
				tool.Arguments = excerpt(*a, preview)
			}
			toolAt[d.ToolCallID] = len(turn.Items)
			turn.Items = append(turn.Items, history.Item{ID: d.ToolCallID, Kind: history.KindTool, At: at, Tool: tool})
		case typeToolDone:
			var d toolDoneData
			if json.Unmarshal(ev.Data, &d) != nil || d.ToolCallID == "" {
				continue
			}
			i, seen := toolAt[d.ToolCallID]
			if !seen {
				i = len(turn.Items)
				toolAt[d.ToolCallID] = i
				turn.Items = append(turn.Items, history.Item{ID: d.ToolCallID, Kind: history.KindTool, At: at, Tool: &history.Tool{}})
			}
			tool := turn.Items[i].Tool
			switch {
			case d.Success == nil:
				tool.Status = "unknown"
			case *d.Success:
				tool.Status = "completed"
			default:
				tool.Status = "failed"
			}
			switch {
			case d.Result != nil && d.Result.Content != "":
				tool.Result = excerpt(d.Result.Content, preview)
			case d.Error != nil && d.Error.Message != "":
				tool.Result = excerpt(d.Error.Message, preview)
			}
			if d.ShellExecution != nil {
				tool.ExitCode = d.ShellExecution.ExitCode
			}
		case typeAbort:
			var d abortData
			_ = json.Unmarshal(ev.Data, &d)
			item := history.Item{ID: ev.ID, Kind: history.KindCancelled, At: at}
			if d.Reason != "" {
				item.Text = excerpt(d.Reason, preview)
			}
			turn.Items = append(turn.Items, item)
			end(at)
		case typeError:
			var d errorData
			_ = json.Unmarshal(ev.Data, &d)
			text := d.Message
			if d.ErrorType != "" {
				text = d.ErrorType + ": " + text
			}
			turn.Items = append(turn.Items, history.Item{ID: ev.ID, Kind: history.KindError, At: at, Text: excerpt(text, preview)})
			end(at)
		}
	}
	turn.Running = seg.newest && !ended
	for i := range turn.Items {
		if t := turn.Items[i].Tool; t != nil && t.Status == "running" && !turn.Running {
			t.Status = "unknown" // no completion will come for it
		}
	}
	return turn, true
}

// ---- Reader ----

func unavailable(u *history.Unavailable) history.Page { return history.Page{Unavailable: u} }

func readFailed(err error) *history.Unavailable {
	return &history.Unavailable{Code: history.ReadFailed, Summary: "the Copilot history file cannot be read: " + err.Error()}
}

// startOf resolves a cursor (empty means the newest end) to the offset to scan
// below. newest is true when that offset is the end of the file.
func startOf(src *source, cursor string) (end int64, newest bool, err error) {
	if cursor == "" {
		end, err = lastLineEnd(src.ra, src.size)
		return end, true, err
	}
	rest, ok := strings.CutPrefix(cursor, cursorPrefix)
	off, perr := strconv.ParseInt(rest, 10, 64)
	if !ok || perr != nil || off <= 0 || off >= src.size {
		return 0, false, history.ErrBadCursor
	}
	head, rerr := readAt(src.ra, off-1, 1+len(typeProbe)+len(typeUser)+1)
	if rerr != nil && rerr != io.EOF {
		return 0, false, rerr
	}
	if len(head) == 0 || head[0] != '\n' {
		return 0, false, history.ErrBadCursor
	}
	if line := head[1:]; bytes.HasPrefix(line, typeProbe) && !bytes.HasPrefix(line[len(typeProbe):], []byte(typeUser+`"`)) {
		return 0, false, history.ErrBadCursor
	}
	return off, false, nil
}

// Page returns up to limit interactions, newest first. A limit of zero or less
// means history.DefaultPageTurns; the caller bounds anything larger. The
// cursor is the byte offset of the oldest returned interaction's user.message.
func (r *Reader) Page(ctx context.Context, target history.Target, cursor string, limit, previewBytes int) (history.Page, error) {
	if limit <= 0 {
		limit = history.DefaultPageTurns
	}
	src, un := r.open(target)
	if un != nil {
		return unavailable(un), nil
	}
	defer src.close()
	end, newest, err := startOf(src, cursor)
	if err != nil {
		if errors.Is(err, history.ErrBadCursor) {
			return history.Page{}, err
		}
		return fail(err)
	}
	it := newSegments(ctx, src, end, newest)
	var page history.Page
	for len(page.Turns) < limit {
		seg, ok, err := it.next()
		if err != nil {
			return fail(err)
		}
		if !ok {
			page.NextCursor = "" // nothing older
			return page, nil
		}
		if turn, ok := buildTurn(seg, previewBytes); ok {
			page.Turns = append(page.Turns, turn)
			page.NextCursor = cursorPrefix + strconv.FormatInt(seg.start, 10)
		}
	}
	// Full page: there is a next page only if an older interaction exists.
	for {
		seg, ok, err := it.next()
		if err != nil {
			return fail(err)
		}
		if !ok {
			page.NextCursor = ""
			return page, nil
		}
		if _, _, ok := userOf(seg); ok {
			return page, nil
		}
	}
}

func fail(err error) (history.Page, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return history.Page{}, err
	}
	return unavailable(readFailed(err)), nil
}

// find walks interactions newest first until visit returns true.
func (r *Reader) find(ctx context.Context, target history.Target, visit func(segment) bool) (*history.Unavailable, error) {
	src, un := r.open(target)
	if un != nil {
		return un, nil
	}
	defer src.close()
	end, err := lastLineEnd(src.ra, src.size)
	if err != nil {
		return readFailed(err), nil
	}
	it := newSegments(ctx, src, end, true)
	for {
		seg, ok, err := it.next()
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			return readFailed(err), nil
		}
		if !ok || visit(seg) {
			return nil, nil
		}
	}
}

// Item returns one item whole, looked up in the interaction turnKey. It fails
// with history.ItemTooLarge when the item exceeds budget bytes.
func (r *Reader) Item(ctx context.Context, target history.Target, turnKey, itemID string, budget int64) (history.Item, error) {
	var (
		turn  history.Turn
		found bool
	)
	un, err := r.find(ctx, target, func(seg segment) bool {
		_, ud, ok := userOf(seg)
		if !ok || ud.InteractionID != turnKey {
			return false
		}
		turn, found = buildTurn(seg, math.MaxInt)
		return true
	})
	if err != nil {
		return history.Item{}, err
	}
	if un != nil {
		return history.Item{}, history.UnavailableError{Unavailable: *un}
	}
	if !found {
		return history.Item{}, history.ErrItemNotFound
	}
	for _, item := range turn.Items {
		if item.ID != itemID {
			continue
		}
		if size := itemBytes(item); budget > 0 && size > budget {
			return history.Item{}, history.ItemTooLarge{Bytes: size, Budget: budget}
		}
		return item, nil
	}
	return history.Item{}, history.ErrItemNotFound
}

func itemBytes(item history.Item) int64 {
	var n int64
	if item.Text != nil {
		n += item.Text.Bytes
	}
	if t := item.Tool; t != nil {
		if t.Arguments != nil {
			n += t.Arguments.Bytes
		}
		if t.Result != nil {
			n += t.Result.Bytes
		}
	}
	return n
}

// Find looks for a native key: a Teamup input ID or direct-message ID found in
// a prompt, a message ID, or an interaction ID. It scans newest first and stops
// after the first interaction that began before since (zero scans the whole
// file). Found is false only after that whole range was read.
func (r *Reader) Find(ctx context.Context, target history.Target, key string, since time.Time) (history.Finding, error) {
	var out history.Finding
	un, err := r.find(ctx, target, func(seg segment) bool {
		uev, ud, ok := userOf(seg)
		if !ok {
			return false
		}
		if ud.InteractionID == key || contains(keysOf(ud), key) {
			turn, _ := buildTurn(seg, 1)
			out = history.Finding{Found: true, NativeTurnID: ud.MessageID, Ended: turn.EndedAt != nil, EndedAt: turn.EndedAt}
			if turn.Key == "" {
				out.Ended, out.EndedAt = false, nil
			}
			return true
		}
		if at := parseTime(uev.Timestamp); !since.IsZero() && at != nil && at.Before(since) {
			return true
		}
		return false
	})
	if err != nil {
		return history.Finding{}, err
	}
	if un != nil {
		return history.Finding{Unavailable: un}, nil
	}
	return out, nil
}

func contains(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}
