package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/4piu/agent-teamup/internal/identity"
)

// React adds or removes the attached member's emoji. The request carries an
// Idempotency-Key, so a reissue after reattachment returns the original
// receipt instead of changing anything twice.
func (room *Room) React(ctx context.Context, remove bool, messageID, emoji, key string) (map[string]any, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"emoji": emoji})
	if err != nil {
		return nil, err
	}
	method := http.MethodPost
	if remove {
		method = http.MethodDelete
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	var receipt map[string]any
	err = room.do(ctx, method, "/v1/messages/"+url.PathEscape(messageID)+"/reactions", body, map[string]string{"Idempotency-Key": key}, &receipt)
	return receipt, err
}

// Reactions reads one page of a message's emoji summaries, or with emoji of
// that emoji's reactors. limit 0 is the core's default page.
func (room *Room) Reactions(ctx context.Context, messageID, emoji, cursor string, limit int) (map[string]any, error) {
	if err := identity.Validate(messageID, "msg"); err != nil {
		return nil, err
	}
	values := url.Values{}
	if emoji != "" {
		values.Set("emoji", emoji)
	}
	if cursor != "" {
		values.Set("cursor", cursor)
	}
	if limit > 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/messages/" + url.PathEscape(messageID) + "/reactions"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	return room.getObject(ctx, path)
}
