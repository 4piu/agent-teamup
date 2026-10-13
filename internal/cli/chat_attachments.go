package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// attachments reads one page of the operator's file list.
func (client *chatAPIClient) attachments(ctx context.Context, options chatOptions, session chatSession) (map[string]any, error) {
	query := url.Values{}
	query.Set("order", "size")
	if order := one(options, "order"); order != "" {
		query.Set("order", order)
	}
	for flag, name := range map[string]string{"channel": "channel_id", "limit": "limit", "cursor": "cursor"} {
		if value := one(options, flag); value != "" {
			query.Set(name, value)
		}
	}
	return client.getObject(ctx, "/v1/attachments?"+query.Encode(), session.Handle)
}

// removeAttachments removes each attachment in order and stops at the first
// failure, reporting what was already removed.
func (client *chatAPIClient) removeAttachments(ctx context.Context, ids []string, session chatSession) (map[string]any, error) {
	removed := []any{}
	for _, id := range ids {
		data, _, err := client.request(ctx, http.MethodDelete, "/v1/attachments/"+url.PathEscape(id), nil, session.Handle, nil)
		if err != nil {
			if len(removed) > 0 {
				return nil, fmt.Errorf("removed %d of %d attachments, then %s: %w", len(removed), len(ids), id, err)
			}
			return nil, err
		}
		value := make(map[string]any)
		if err := decodeJSONObject(data, &value); err != nil {
			return nil, errors.New("local API returned invalid JSON")
		}
		removed = append(removed, value["attachment"])
	}
	return map[string]any{"removed": removed}, nil
}

func writeHumanAttachments(writer io.Writer, object map[string]any) error {
	items, _ := object["attachments"].([]any)
	if _, err := fmt.Fprintf(writer, "%v attachments, %v bytes in all\n", object["total_count"], object["total_bytes"]); err != nil {
		return err
	}
	for _, item := range items {
		entry, _ := item.(map[string]any)
		if _, err := fmt.Fprintf(writer, "%v  %v bytes  %v  %v  %v in %v\n", entry["id"], entry["size_bytes"],
			entry["created_at"], entry["file_name"], entry["message_id"], entry["channel_id"]); err != nil {
			return err
		}
	}
	if next, ok := object["next_cursor"].(string); ok {
		_, err := fmt.Fprintf(writer, "More: --cursor %s\n", next)
		return err
	}
	return nil
}

func writeHumanRemovedAttachments(writer io.Writer, object map[string]any) error {
	items, _ := object["removed"].([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		if _, err := fmt.Fprintf(writer, "Removed %v (%v)\n", entry["id"], entry["file_name"]); err != nil {
			return err
		}
	}
	return nil
}

// humanStatus shows the person's status, or sets it (always as their own
// choice, never automatic).
func (client *chatAPIClient) humanStatus(ctx context.Context, args []string, session chatSession) (map[string]any, error) {
	if len(args) == 0 {
		member, err := client.getObject(ctx, "/v1/members/"+url.PathEscape(session.MemberID), session.Handle)
		if err != nil {
			return nil, err
		}
		return map[string]any{"human_status": member["human_status"]}, nil
	}
	body, err := json.Marshal(map[string]any{"state": args[0], "automatic": false})
	if err != nil {
		return nil, err
	}
	data, _, err := client.request(ctx, http.MethodPut, "/v1/session/human-status", body, session.Handle, nil)
	if err != nil {
		return nil, err
	}
	value := make(map[string]any)
	if err := decodeJSONObject(data, &value); err != nil {
		return nil, errors.New("local API returned invalid JSON")
	}
	return value, nil
}
