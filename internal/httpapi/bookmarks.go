package httpapi

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

type bookmarkDocument struct {
	BookmarkedAt string          `json:"bookmarked_at"`
	Message      messageDocument `json:"message"`
}

func (server *Server) addBookmark(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	if _, ok := actingMember(writer, request, snapshot); !ok {
		return
	}
	messageID := request.PathValue("message_id")
	at, err := server.repository.AddBookmark(request.Context(), actor, messageID)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]string{"message_id": messageID, "bookmarked_at": formatTime(at)})
}

func (server *Server) removeBookmark(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	if _, ok := actingMember(writer, request, snapshot); !ok {
		return
	}
	if err := server.repository.RemoveBookmark(request.Context(), actor, request.PathValue("message_id")); err != nil {
		writeError(writer, mapError(err))
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) listBookmarks(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	if _, ok := actingMember(writer, request, snapshot); !ok {
		return
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err == nil {
		err = validateQueryValues(query, "before", "limit")
	}
	if err != nil {
		writeBookmarkInputError(writer, err)
		return
	}
	limit, err := memberQueryInt(request, "limit", 20)
	if err != nil || limit < 1 || limit > 100 {
		writeBookmarkInputError(writer, errors.New("limit must be between 1 and 100"))
		return
	}
	before := query.Get("before")
	if query.Has("before") && before == "" {
		writeBookmarkInputError(writer, errors.New("before must be a bookmark cursor"))
		return
	}
	page, err := server.repository.ListBookmarks(request.Context(), viewerFromSession(snapshot), before, int(limit))
	if errors.Is(err, chat.ErrInvalidRequest) {
		writeBookmarkInputError(writer, err)
		return
	}
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	documents := make([]bookmarkDocument, 0, len(page.Bookmarks))
	for _, item := range page.Bookmarks {
		documents = append(documents, bookmarkDocument{BookmarkedAt: formatTime(item.BookmarkedAt), Message: messageToDocument(item.Message)})
	}
	writeJSON(writer, http.StatusOK, struct {
		Bookmarks  []bookmarkDocument `json:"bookmarks"`
		NextBefore *string            `json:"next_before"`
	}{Bookmarks: documents, NextBefore: page.NextBefore})
}

func writeBookmarkInputError(writer http.ResponseWriter, err error) {
	writeError(writer, apiError{Status: http.StatusBadRequest, Code: "input_invalid", Message: err.Error()})
}
