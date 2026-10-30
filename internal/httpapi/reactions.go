package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/4piu/agent-teamup/internal/session"
)

type reactionRequestBody struct {
	Emoji string `json:"emoji"`
}

func (server *Server) addReaction(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	server.changeReaction(writer, request, actor, server.repository.AddReaction)
}

// removeReaction takes the emoji in a JSON body, like add, so the emoji never
// has to be encoded in the path.
func (server *Server) removeReaction(writer http.ResponseWriter, request *http.Request, _ session.Session, actor chat.Actor) {
	server.changeReaction(writer, request, actor, server.repository.RemoveReaction)
}

func (server *Server) changeReaction(writer http.ResponseWriter, request *http.Request, actor chat.Actor,
	change func(ctx context.Context, actor chat.Actor, request chat.ReactionRequest) (chat.ReactionReceipt, error)) {
	key, err := idempotencyKey(request.Header)
	if err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	var body reactionRequestBody
	if err := decodeStrictRequired(request, &body, maxRequestBodyBytes, "emoji"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	receipt, err := change(request.Context(), actor, chat.ReactionRequest{
		MessageID: request.PathValue("message_id"), Emoji: body.Emoji, IdempotencyKey: key,
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"message_id": receipt.MessageID, "emoji": receipt.Emoji,
		"changed": receipt.Changed, "reactions_sequence": receipt.ReactionsSequence})
}

type reactorDocument struct {
	MemberID    string `json:"member_id"`
	DisplayName string `json:"display_name"`
	Membership  string `json:"membership"`
	CreatedAt   string `json:"created_at"`
}

// listReactions pages a message's emoji summaries, or with emoji= that
// emoji's reactors. A cursor from an earlier reaction state is refused with
// 409 reactions_changed, and the client restarts from the first page.
func (server *Server) listReactions(writer http.ResponseWriter, request *http.Request, caller session.Session, actor chat.Actor) {
	if err := validateQuery(request, "emoji", "cursor", "limit"); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	query := request.URL.Query()
	filter := chat.ReactionFilter{MessageID: request.PathValue("message_id"), Emoji: query.Get("emoji"),
		Cursor: query.Get("cursor"), Viewer: viewerFromSession(caller)}
	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil {
			writeError(writer, invalidRequest(errors.New("limit must be an integer")))
			return
		}
		filter.Limit = limit
	}
	if !query.Has("emoji") {
		page, err := server.repository.ListReactionSummaries(request.Context(), filter)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		items := make([]messagewire.ReactionSummary, 0, len(page.Items))
		for _, item := range page.Items {
			items = append(items, item.Document())
		}
		writeJSON(writer, http.StatusOK, map[string]any{"sequence": page.Sequence, "items": items, "next_cursor": optionalCursor(page.NextCursor)})
		return
	}
	if filter.Emoji == "" {
		writeError(writer, mapError(chat.ErrInvalidEmoji))
		return
	}
	page, err := server.repository.ListReactors(request.Context(), filter)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	items := make([]reactorDocument, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, reactorDocument{MemberID: item.MemberID, DisplayName: item.DisplayName,
			Membership: string(item.Membership), CreatedAt: item.CreatedAt.UTC().Format(time.RFC3339Nano)})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"sequence": page.Sequence, "items": items, "next_cursor": optionalCursor(page.NextCursor)})
}

func optionalCursor(value string) any {
	if value == "" {
		return nil
	}
	return value
}
