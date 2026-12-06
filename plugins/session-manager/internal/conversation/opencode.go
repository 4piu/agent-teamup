package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"strconv"
)

// ReadOpenCode opens the app database read-only. The query keeps paging and
// byte limits in SQLite as well as in Go, so a large row isn't materialized.
func ReadOpenCode(ctx context.Context, path, subject string, q adapter.HistoryQuery) (adapter.HistoryPage, error) {
	p := adapter.HistoryPage{Conversation: subject, Items: []adapter.HistoryItem{}}
	state, replaced, err := readPosition(subject, q, false)
	offset := state.Offset
	if state.Scan != "" {
		return p, ErrCursor
	}
	if err != nil {
		return p, err
	}
	p.Replaced = replaced
	if replaced {
		q = adapter.HistoryQuery{}
	}
	if _, err = os.Stat(path); err != nil {
		return p, err
	}
	u := storage.SQLiteFileURL(path)
	query := url.Values{"mode": {"ro"}}
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return p, err
	}
	defer db.Close()
	after := q.After != ""
	where, order := "", "DESC"
	args := []any{subject}
	if after {
		where = " AND seq >= ?"
		order = "ASC"
		args = append(args, offset)
	} else if q.Before != "" {
		where = " AND seq < ?"
		if state.Index != nil {
			where = " AND seq <= ?"
		}
		args = append(args, offset)
	}
	rows, err := db.QueryContext(ctx, `SELECT id,seq,type,length(CAST(data AS BLOB)),CASE WHEN length(CAST(data AS BLOB))<=8388608 THEN data ELSE '' END FROM session_message WHERE session_id=?`+where+` ORDER BY seq `+order, args...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	hasParts, err := openCodeHasParts(ctx, db)
	if err != nil {
		return p, err
	}
	var records []record
	scanned := int64(0)
	var oldest, newest int64
	var partial *position
	for rows.Next() {
		var id, kind, data string
		var seq, size int64
		if err = rows.Scan(&id, &seq, &kind, &size, &data); err != nil {
			return p, err
		}
		var parts []OpenCodePart
		// A row's parts count against the read budget with its own data, and
		// are read only when the row fits it (AT-371 OC-2).
		if hasParts && kind == "assistant" && size <= scanBudget && openCodeContentEmpty([]byte(data)) {
			var extra int64
			if extra, err = openCodePartBytes(ctx, db, id); err != nil {
				return p, err
			}
			size += extra
			if size <= scanBudget {
				if parts, err = openCodeParts(ctx, db, id); err != nil {
					return p, err
				}
			}
		}
		items := ParseOpenCodeParts(id, kind, []byte(data), parts)
		if size > scanBudget {
			items = []adapter.HistoryItem{gapItem(subject, seq, size)}
		}
		if scanned > 0 && scanned+min(size, scanBudget) > scanBudget {
			break
		}
		lo, hi := 0, len(items)
		if state.Index != nil && seq == offset {
			if *state.Index > len(items) {
				return p, ErrCursor
			}
			if after {
				lo = *state.Index
			} else {
				hi = *state.Index
			}
		}
		selected := []adapter.HistoryItem{}
		if after {
			i := lo
			for i < hi {
				trial := append(append([]adapter.HistoryItem(nil), selected...), items[i])
				if !fits(append(assemble(records, false), trial...)) {
					break
				}
				selected = trial
				i++
			}
			if i < hi {
				partial = &position{Conversation: subject, Offset: seq, Index: &i}
			}
		} else {
			i := hi
			for i > lo {
				trial := append([]adapter.HistoryItem{items[i-1]}, selected...)
				if !fits(append(trial, assemble(records, true)...)) {
					break
				}
				selected = trial
				i--
			}
			if i > lo {
				partial = &position{Conversation: subject, Offset: seq, Index: &i}
			}
		}
		records = append(records, record{start: seq, end: seq, items: selected})

		scanned += min(size, scanBudget)
		if oldest == 0 || seq < oldest {
			oldest = seq
		}
		if seq > newest {
			newest = seq
		}
		if partial != nil || scanned >= scanBudget {
			break
		}
	}
	if err = rows.Err(); err != nil {
		return p, err
	}
	if len(records) == 0 {
		var count int
		if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_message WHERE session_id=?`, subject).Scan(&count); err != nil {
			return p, err
		}
		if count == 0 {
			return p, os.ErrNotExist
		}
	}
	if err = rows.Close(); err != nil {
		return p, err
	}
	p.Items = assemble(records, !after)
	if oldest > 0 {
		var prior bool
		if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_message WHERE session_id=? AND seq<?)`, subject, oldest).Scan(&prior); err != nil {
			return p, err
		}
		if prior {
			p.Older = cursor(subject, oldest)
		}
	}
	if newest == 0 {
		newest = offset
	}
	p.Newer = cursor(subject, newest)
	if partial != nil {
		if after {
			p.Newer = encode(*partial)
		} else {
			p.Older = encode(*partial)
		}
	}
	return p, nil
}

// openCodeHasParts reports whether the database has the session_part table
// (OpenCode 2.4 and later); an older database reads as before (OC-3).
func openCodeHasParts(ctx context.Context, db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='session_part'`).Scan(&n)
	return n > 0, err
}

// openCodeContentEmpty reports whether an assistant row has no inline
// content, so that it takes its content from its parts (OC-1).
func openCodeContentEmpty(raw []byte) bool {
	var data struct{ Content []json.RawMessage }
	return json.Unmarshal(raw, &data) == nil && len(data.Content) == 0
}

// openCodePartBytes is the size of one message's parts, read before them.
func openCodePartBytes(ctx context.Context, db *sql.DB, messageID string) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE(SUM(length(CAST(data AS BLOB))),0) FROM session_part WHERE message_id=?`, messageID).Scan(&n)
	return n, err
}

// openCodeParts reads one message's parts in ordinal order; the caller has
// checked that they fit the read budget.
func openCodeParts(ctx context.Context, db *sql.DB, messageID string) ([]OpenCodePart, error) {
	rows, err := db.QueryContext(ctx, `SELECT ordinal,data FROM session_part WHERE message_id=? ORDER BY ordinal`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parts []OpenCodePart
	for rows.Next() {
		var p OpenCodePart
		var data string
		if err = rows.Scan(&p.Ordinal, &data); err != nil {
			return nil, err
		}
		p.Data = []byte(data)
		parts = append(parts, p)
	}
	return parts, rows.Err()
}

func gapItem(subject string, offset, size int64) adapter.HistoryItem {
	n, unit := float64(size)/1024, "KB"
	if size >= 1<<20 {
		n = float64(size) / (1 << 20)
		unit = "MB"
	}
	return TextItem(strconv.FormatInt(offset, 10), "gap", fmt.Sprintf("Part of the conversation was too large to show (%.1f %s).", n, unit))
}
