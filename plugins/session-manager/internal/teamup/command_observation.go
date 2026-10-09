package teamup

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

// InspectCommand observes only this service's exact command. An uncertain
// result can cover a pending uncertainty report, but is never native proof.
func (client *Client) InspectCommand(ctx context.Context, commandID string) (Command, error) {
	if !commandIDForRegistration.MatchString(commandID) {
		return Command{}, errors.New("invalid command ID")
	}
	var envelope struct {
		Command Command `json:"command"`
	}
	if err := client.request(ctx, http.MethodGet, "/v1/service-commands/"+url.PathEscape(commandID), nil, http.StatusOK, &envelope); err != nil {
		return Command{}, err
	}
	if envelope.Command.ID != commandID || envelope.Command.ServiceID != client.document.ServiceID || envelope.Command.Revision < 1 {
		return Command{}, errors.New("Teamup returned a different or invalid command")
	}
	switch envelope.Command.State {
	case "accepted", "dispatched", "succeeded", "failed", "cancelled", "outcome_unknown":
		return envelope.Command, nil
	default:
		return Command{}, errors.New("Teamup returned an invalid command state")
	}
}
