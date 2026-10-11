package localroom

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

// Instruction returns the full current document, or nil for a definite 404.
// It follows the caller's intent and never consumes pending presentation state.
func (room *Room) Instruction(ctx context.Context, channelID string) (*connectorchat.Instruction, error) {
	if err := identity.Validate(channelID, "chn"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, room.options.RequestTimeout)
	defer cancel()
	var instruction connectorchat.Instruction
	err := room.do(ctx, http.MethodGet, "/v1/channels/"+url.PathEscape(channelID)+"/instructions", nil, nil, &instruction)
	var failure *apiError
	if errors.As(err, &failure) && failure.status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if instruction.ChannelID != channelID || instruction.Revision < 1 || instruction.Removed {
		return nil, errors.New("Teamup returned an invalid current instruction")
	}
	return &instruction, nil
}
