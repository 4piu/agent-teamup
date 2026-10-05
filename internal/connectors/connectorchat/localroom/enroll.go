package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// JoinOutcome is the server's enrollment state at the join's check point.
type JoinOutcome string

const (
	JoinEnrolled           JoinOutcome = "enrolled"
	JoinDismissedSinceJoin JoinOutcome = "dismissed_since_join"
	JoinManagedOwned       JoinOutcome = "managed_owned"
)

// JoinResult reports an explicit join. It carries no session or handle.
type JoinResult struct {
	Outcome            JoinOutcome
	Replayed           bool
	MemberID           string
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
		Outcome  JoinOutcome `json:"outcome"`
		Replayed bool        `json:"replayed"`
		Member   struct {
			ID string `json:"id"`
		} `json:"member"`
		EnrollmentRevision int64 `json:"enrollment_revision"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, options.RequestTimeout)
	err = request(requestCtx, client, http.MethodPost, "/v1/sessions/agent:join", body, "", nil, &response)
	cancel()
	if err != nil {
		return JoinResult{}, err
	}
	switch response.Outcome {
	case JoinEnrolled, JoinDismissedSinceJoin, JoinManagedOwned:
	default:
		return JoinResult{}, errors.New("Teamup join returned an unknown outcome")
	}
	if response.Member.ID == "" && response.Outcome != JoinManagedOwned {
		return JoinResult{}, errors.New("incomplete Teamup join response")
	}
	return JoinResult{Outcome: response.Outcome, Replayed: response.Replayed,
		MemberID: response.Member.ID, EnrollmentRevision: response.EnrollmentRevision}, nil
}
