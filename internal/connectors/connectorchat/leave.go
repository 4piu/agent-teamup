package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type LeaveInput struct {
	IdempotencyKey string `json:"idempotency_key" jsonschema:"a new key for this irreversible leave request; reuse only for the identical request"`
}

const LeaveDescription = "Permanently leave Teamup as this membership. History remains; ordinary room access ends immediately. Use a new idempotency_key. A lost response leaves the request outcome unconfirmed."

var ErrLeaveUnconfirmed = errors.New("Teamup leave result is unconfirmed")
var ErrMembershipEndedLeaveUnconfirmed = errors.New("Teamup membership ended; the leave result is unconfirmed")

type LeavingRoom interface {
	Leave(context.Context, LeaveInput) (map[string]any, error)
}

// ValidateLeavePayload runs before attachment access on persistent bridges.
func ValidateLeavePayload(raw []byte) error {
	var input LeaveInput
	if err := decodeOneCallInput(raw, &input); err != nil {
		return err
	}
	return ValidateJoinKey(input.IdempotencyKey)
}

func ExecuteLeave(ctx context.Context, room any, input LeaveInput) (map[string]any, error) {
	if err := ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, err
	}
	leaver, ok := room.(LeavingRoom)
	if !ok {
		return nil, ErrUnsupportedToolMethod
	}
	return leaver.Leave(ctx, input)
}

// LeaveOnce never reconnects, retries, or infers causation from a revoked
// session. Only a validated DismissalResult says what the leave request did.
func LeaveOnce(ctx context.Context, pin PinnedMember, input LeaveInput, request func(context.Context, []byte, *map[string]any) error, ended func()) (map[string]any, error) {
	if err := ValidateJoinKey(input.IdempotencyKey); err != nil {
		return nil, err
	}
	if err := pin.Validate(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var value map[string]any
	if err := request(ctx, body, &value); err != nil {
		var code interface{ APIErrorCode() string }
		var status interface{ APIErrorStatus() int }
		if errors.As(err, &code) && errors.As(err, &status) && status.APIErrorStatus() == 409 && code.APIErrorCode() == "member_dismissed" {
			ended()
			return nil, errors.Join(ErrMembershipEndedLeaveUnconfirmed, err)
		}
		if errors.As(err, &status) && status.APIErrorStatus() >= 400 && status.APIErrorStatus() < 500 && status.APIErrorStatus() != 401 {
			return nil, err
		}
		return nil, errors.Join(ErrLeaveUnconfirmed, err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, errors.Join(ErrLeaveUnconfirmed, err)
	}
	var result struct {
		Result      string `json:"result"`
		DismissalID string `json:"dismissal_id"`
		Member      struct {
			ID             string `json:"id"`
			Membership     string `json:"membership"`
			AuthorityEpoch int64  `json:"authority_epoch"`
		} `json:"member"`
		Cleanup struct {
			State string `json:"state"`
		} `json:"cleanup"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, errors.Join(ErrLeaveUnconfirmed, err)
	}
	if (result.Result != "dismissed" && result.Result != "already_dismissed") ||
		result.DismissalID == "" || result.Member.ID != pin.MemberID || result.Member.Membership != "dismissed" ||
		result.Member.AuthorityEpoch <= pin.AuthorityEpoch || (result.Cleanup.State != "pending" && result.Cleanup.State != "none" && result.Cleanup.State != "not_recorded") {
		return nil, fmt.Errorf("%w: invalid dismissal receipt", ErrLeaveUnconfirmed)
	}
	ended()
	return value, nil
}
