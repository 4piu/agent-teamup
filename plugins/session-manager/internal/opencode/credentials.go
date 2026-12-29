package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// HasActiveCredential reports stored sign-in presence, not remote validity.
// Credential values are deliberately left undecoded and never returned.
func (controller *Controller) HasActiveCredential(ctx context.Context) (bool, error) {
	var raw json.RawMessage
	if err := controller.requestBoundedStatus(ctx, http.MethodGet, "/api/credential", nil, nil, &raw, maximumResponse, http.StatusOK, false); err != nil {
		return false, err
	}
	var response struct {
		Data *[]struct {
			Active *bool `json:"active"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Data == nil {
		return false, errors.New("OpenCode returned an invalid credential list")
	}
	active := false
	for _, credential := range *response.Data {
		if credential.Active == nil {
			return false, errors.New("OpenCode returned an invalid credential entry")
		}
		active = active || *credential.Active
	}
	return active, nil
}
