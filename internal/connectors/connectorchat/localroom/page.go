package localroom

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// readPage retries an oversized raw page at the same traversal boundary with
// fewer items. It never advances a cursor or changes a filter. Only a body-size
// error permits this retry; malformed JSON and server errors stay visible.
//
// Decision: shrink the raw HTTP window before model-facing selection. Serves:
// readable mail/history after settings changes and with escape-heavy content.
// Evidence: 100 valid 1 MiB messages can exceed the 24 MiB transport guard.
// Alternative: estimating from raw text misses JSON expansion and metadata.
// Cost: at most seven smaller reads, within one request deadline. One valid
// message (1 MiB text, at most 128 recipients) fits the guard even at maximum
// JSON expansion; an oversized single-item response remains a corrupt-response
// error, not permission to disable the guard or truncate the item.
func (room *Room) readPage(ctx context.Context, path string, query url.Values, target any) error {
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	limit := 100 // public maximum; an omitted limit may use a smaller server default
	if value := query.Get("limit"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	for {
		err := room.do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, nil, target)
		if !errors.Is(err, errResponseTooLarge) || limit <= 1 || ctx.Err() != nil {
			return err
		}
		limit = max(1, limit/2)
		query.Set("limit", strconv.Itoa(limit))
	}
}
