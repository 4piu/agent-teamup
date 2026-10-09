package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// roomSettings reads the room policy and, when --allow-dismissed-rejoin is
// given, updates it at the revision just read.
func (client *chatAPIClient) roomSettings(ctx context.Context, options chatOptions, session chatSession) (map[string]any, error) {
	current, err := client.getObject(ctx, "/v1/room/settings", session.Handle)
	if err != nil {
		return nil, err
	}
	value := one(options, "allow-dismissed-rejoin")
	if value == "" {
		return current, nil
	}
	number, ok := current["revision"].(json.Number)
	if !ok {
		return nil, fmt.Errorf("room settings response has no revision")
	}
	revision, err := number.Int64()
	if err != nil {
		return nil, fmt.Errorf("room settings revision: %w", err)
	}
	body, err := json.Marshal(map[string]any{"expected_revision": revision, "allow_dismissed_rejoin": value == "on"})
	if err != nil {
		return nil, err
	}
	data, _, err := client.request(ctx, http.MethodPatch, "/v1/room/settings", body, session.Handle, nil)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var updated map[string]any
	if err := decoder.Decode(&updated); err != nil {
		return nil, fmt.Errorf("decode room settings: %w", err)
	}
	return updated, nil
}
