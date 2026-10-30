package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

func (c *Controller) Compact(ctx context.Context, id string) error {
	if !ValidSessionID(id) {
		return errors.New("exact OpenCode session ID is required")
	}
	return c.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(id)+"/compact", nil, struct{}{}, nil)
}
func (c *Controller) Interrupt(ctx context.Context, id string) (bool, error) {
	if !ValidSessionID(id) {
		return false, errors.New("exact OpenCode session ID is required")
	}
	var response struct {
		Interrupted bool `json:"interrupted"`
	}
	err := c.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(id)+"/interrupt", nil, nil, &response)
	return response.Interrupted, err
}
func (c *Controller) WaitIdle(ctx context.Context, id string) error {
	if !ValidSessionID(id) {
		return errors.New("exact OpenCode session ID is required")
	}
	return c.request(ctx, http.MethodPost, "/api/experimental/session/"+url.PathEscape(id)+"/wait", c.locationQuery(), nil, nil)
}
