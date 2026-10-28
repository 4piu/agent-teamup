package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"net/http"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// JoinOutcome is the server's enrollment state at the join's check point.
type JoinOutcome string

const (
	JoinEnrolled         JoinOutcome = "enrolled"
	JoinDismissed        JoinOutcome = "dismissed"
	JoinRefusedDismissed JoinOutcome = "refused_dismissed"
	JoinManagedOwned     JoinOutcome = "managed_owned"
)

// JoinResult reports an explicit join. It carries no session or handle.
type JoinResult struct {
	RoomInstructions   *connectorchat.RoomInstructions
	Outcome            JoinOutcome
	Replayed           bool
	MemberID           string
	AuthorityEpoch     int64
	EnrollmentRevision int64
}

var joinKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// Enroll performs one explicit BYOC join for options.Subject, before any Room
// exists. It verifies the expected room, ensures the local server, and posts
// the enrollment-only join once, with each phase bounded by RequestTimeout even
// under a Background caller. It creates no lease, no presence and no session,
// and never retries: a caller whose outcome is uncertain retries explicitly
// with the same key, which the server treats as a replay. On JoinEnrolled the
// caller attaches with New; a fenced Room is never reopened.
func Enroll(ctx context.Context, options Options, key string) (JoinResult, error) {
	if ctx == nil {
		return JoinResult{}, errors.New("join context is required")
	}
	if options.ManagedContext != nil {
		return JoinResult{}, errors.New("managed conversations are acquired by their service, not joined")
	}
	if !joinKeyPattern.MatchString(key) {
		return JoinResult{}, errors.New("join key must be 1-128 characters of A-Z, a-z, 0-9, '.', '_', '~' or '-'")
	}
	if err := options.normalize(); err != nil {
		return JoinResult{}, err
	}
	base, err := connectorchat.BootstrapBody(options.Profile, options.Subject)
	if err != nil {
		return JoinResult{}, err
	}
	var fields map[string]any
	if err := json.Unmarshal(base, &fields); err != nil {
		return JoinResult{}, err
	}
	fields["idempotency_key"] = key
	body, err := json.Marshal(fields)
	if err != nil {
		return JoinResult{}, err
	}
	client, err := connectRoom(ctx, options)
	if err != nil {
		return JoinResult{}, err
	}
	defer client.CloseIdleConnections()
	var response struct {
		ConnectorProtocol  *int            `json:"connector_protocol"`
		RoomInstructions   json.RawMessage `json:"room_instructions"`
		Outcome            JoinOutcome     `json:"outcome"`
		Replayed           *bool           `json:"replayed"`
		Member             json.RawMessage `json:"member"`
		EnrollmentRevision json.RawMessage `json:"enrollment_revision"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, options.RequestTimeout)
	err = request(requestCtx, client, http.MethodPost, "/v1/sessions/agent:join", body, "", nil, &response)
	cancel()
	if err != nil {
		return JoinResult{}, err
	}
	switch response.Outcome {
	case JoinEnrolled, JoinDismissed, JoinRefusedDismissed, JoinManagedOwned:
	default:
		return JoinResult{}, errors.New("Teamup join returned an unknown outcome")
	}
	// The join route issues no session, so there is nothing to close; the
	// room has already recorded the join and the member stays enrolled.
	if err := connectorprotocol.CheckRoom(connectorprotocol.RoomProtocol(response.ConnectorProtocol)); err != nil {
		return JoinResult{}, err
	}
	if response.Replayed == nil || len(response.Member) == 0 || len(response.EnrollmentRevision) == 0 {
		return JoinResult{}, errors.New("incomplete Teamup join response")
	}
	var member *struct {
		ID             string `json:"id"`
		AuthorityEpoch int64  `json:"authority_epoch"`
	}
	var revision *int64
	if json.Unmarshal(response.Member, &member) != nil || json.Unmarshal(response.EnrollmentRevision, &revision) != nil {
		return JoinResult{}, errors.New("invalid Teamup join response")
	}
	if len(response.RoomInstructions) == 0 {
		return JoinResult{}, errors.New("Teamup join omitted room policy context")
	}
	var policy *connectorchat.RoomInstructions
	if err := json.Unmarshal(response.RoomInstructions, &policy); err != nil {
		return JoinResult{}, err
	}
	if response.Outcome == JoinEnrolled {
		if policy == nil || options.ExpectedRoomID != "" && policy.RoomID != options.ExpectedRoomID {
			return JoinResult{}, errors.New("Teamup join returned missing or wrong-room policy")
		}
	} else if policy != nil {
		return JoinResult{}, errors.New("unsuccessful Teamup join returned policy context")
	}
	result := JoinResult{Outcome: response.Outcome, Replayed: *response.Replayed}
	result.RoomInstructions = policy
	if response.Outcome == JoinRefusedDismissed {
		if member != nil || revision != nil {
			return JoinResult{}, errors.New("refused Teamup join returned an incarnation")
		}
		return result, nil
	}
	if member == nil || member.ID == "" || member.AuthorityEpoch < 1 || revision == nil || *revision < 0 {
		return JoinResult{}, errors.New("incomplete Teamup join incarnation")
	}
	result.MemberID, result.EnrollmentRevision = member.ID, *revision
	result.AuthorityEpoch = member.AuthorityEpoch
	return result, nil
}
