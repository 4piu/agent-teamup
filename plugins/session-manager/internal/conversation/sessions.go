package conversation

import (
	"context"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

type sessionCursor struct {
	Kind    string `json:"k"`
	Session string `json:"session"`
	Native  string `json:"cursor,omitempty"`
}
type sessionDirectory interface {
	ConversationSessions(context.Context, string) ([]string, error)
}

var clearedCodexHistory = history.Unavailable{Code: history.NotLoaded, Summary: "Codex native history from before Clear is unavailable; the saved Teamup activity is shown. The old conversation is never resumed."}

func (s Service) forSession(ctx context.Context, bindingID, session string) (Service, error) {
	binding, err := s.Store.Get(ctx, bindingID)
	if err != nil {
		return Service{}, err
	}
	scoped := s
	scoped.clearedCodex = binding.AdapterID == "codex-app-server" && binding.NativeLocator != session
	scoped.Store = sessionStore{Store: s.Store, session: session}
	return scoped, nil
}

func (s Service) sessions(ctx context.Context, bindingID string) ([]string, error) {
	binding, err := s.Store.Get(ctx, bindingID)
	if err != nil {
		return nil, err
	}
	sessions := []string{}
	if binding.NativeLocator != "" {
		sessions = append(sessions, binding.NativeLocator)
	}
	if source, ok := s.Store.(sessionDirectory); ok {
		old, err := source.ConversationSessions(ctx, bindingID)
		if err != nil {
			return nil, err
		}
		for _, id := range old {
			if id != binding.NativeLocator {
				sessions = append(sessions, id)
			}
		}
	}
	return sessions, nil
}

// Conversation keeps older cleared sessions pageable through the same worker.
// Each inner reader sees only that session's log, avoiding duplicate entries.
func (s Service) Conversation(ctx context.Context, bindingID string, limit int, cursor string) (ConversationPage, error) {
	sessions, err := s.sessions(ctx, bindingID)
	if err != nil {
		return ConversationPage{}, err
	}
	if _, scoped := s.Store.(sessionDirectory); !scoped {
		return s.conversationSingle(ctx, bindingID, limit, cursor)
	}
	session := ""
	native := cursor
	if cursor != "" {
		var in sessionCursor
		if decodeCursor(cursor, &in) != nil || in.Kind != "sessions" || in.Session == "" {
			return ConversationPage{}, ErrInvalidCursor
		}
		session, native = in.Session, in.Native
	}
	index := 0
	if session == "" {
		if len(sessions) == 0 {
			return s.conversationSingle(ctx, bindingID, limit, cursor)
		}
		session = sessions[0]
	} else {
		index = -1
		for i, id := range sessions {
			if id == session {
				index = i
				break
			}
		}
		if index < 0 {
			return ConversationPage{}, ErrInvalidCursor
		}
	}
	scoped, err := s.forSession(ctx, bindingID, session)
	if err != nil {
		return ConversationPage{}, err
	}
	page, err := scoped.conversationSingle(ctx, bindingID, limit, native)
	if err != nil {
		return page, err
	}
	var next sessionCursor
	if page.NextCursor != nil {
		next = sessionCursor{Kind: "sessions", Session: session, Native: *page.NextCursor}
	} else if index+1 < len(sessions) {
		next = sessionCursor{Kind: "sessions", Session: sessions[index+1]}
	}
	if next.Session != "" {
		value, err := encodeCursor(next)
		if err != nil {
			return ConversationPage{}, err
		}
		page.NextCursor = &value
	}
	return page, nil
}

type sessionStore struct {
	Store
	session string
}

func (s sessionStore) Get(ctx context.Context, id string) (store.Binding, error) {
	b, err := s.Store.Get(ctx, id)
	b.NativeLocator = s.session
	return b, err
}
func (s sessionStore) ListTurns(ctx context.Context, id string, before int64, limit int) ([]turnlog.Turn, error) {
	var out []turnlog.Turn
	for len(out) < limit {
		rows, err := s.Store.ListTurns(ctx, id, before, limit)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if row.NativeSessionID == s.session {
				out = append(out, row)
			}
		}
		if len(rows) < limit {
			break
		}
		before = rows[len(rows)-1].Seq
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
func (s sessionStore) TurnsByKeys(ctx context.Context, id string, keys []string) ([]turnlog.Turn, error) {
	rows, err := s.Store.TurnsByKeys(ctx, id, keys)
	var out []turnlog.Turn
	for _, row := range rows {
		if row.NativeSessionID == s.session {
			out = append(out, row)
		}
	}
	return out, err
}
func (s sessionStore) LogOnlyCandidates(ctx context.Context, id string, after, before int64, limit int) ([]turnlog.Turn, error) {
	var out []turnlog.Turn
	for len(out) < limit {
		rows, err := s.Store.LogOnlyCandidates(ctx, id, after, before, limit)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			if row.NativeSessionID == s.session {
				out = append(out, row)
			}
		}
		if len(rows) < limit {
			break
		}
		before = rows[len(rows)-1].Seq
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// itemFromSessions tries the current and retained native histories without
// resuming any of them. Readers' turn and item keys remain unchanged.
func (s Service) itemFromSessions(ctx context.Context, bindingID, turnKey, itemID string) (history.Item, error) {
	sessions, err := s.sessions(ctx, bindingID)
	if err != nil {
		return history.Item{}, err
	}
	if len(sessions) == 0 {
		return s.itemSingle(ctx, bindingID, turnKey, itemID)
	}
	var first error
	for _, session := range sessions {
		scoped, err := s.forSession(ctx, bindingID, session)
		if err != nil {
			return history.Item{}, err
		}
		item, err := scoped.itemSingle(ctx, bindingID, turnKey, itemID)
		if err == nil {
			return item, nil
		}
		if first == nil {
			first = err
		}
	}
	return history.Item{}, first
}
