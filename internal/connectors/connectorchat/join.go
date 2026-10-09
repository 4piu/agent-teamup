package connectorchat

import (
	"errors"
	"regexp"
	"strings"
)

// JoinRequest is the model-visible input of a connector's explicit join tool.
// Identity never comes from these fields: SessionID is only an optional
// cross-check against the adapter's harness-verified subject. An explicit JSON
// null decodes to nil and is treated exactly like omission (it supplies no
// claim).
type JoinRequest struct {
	IdempotencyKey string  `json:"idempotency_key" jsonschema:"caller-chosen join intent key, 1-128 of A-Z a-z 0-9 . _ ~ -; reuse it only to retry the same join"`
	SessionID      *string `json:"session_id,omitempty" jsonschema:"optional native session or thread ID to cross-check; omit it to use the harness-verified identity"`
}

var (
	ErrSubjectNotVerified     = errors.New("this conversation's identity is not verified")
	ErrInvalidSuppliedSubject = errors.New("supplied session_id is malformed")
	ErrSubjectMismatch        = errors.New("supplied session_id does not match this conversation's verified identity")
	ErrInvalidJoinKey         = errors.New("idempotency_key must be 1-128 of A-Z a-z 0-9 . _ ~ -")
)

const maxSuppliedSubjectBytes = 128

const DismissedMembershipHint = "this membership ended permanently; a fresh explicit join creates a new member only if the room allows dismissed conversations to rejoin"

var joinKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

// ValidateJoinKey checks a join intent key with the same pattern as core
// enrollment and localroom.Enroll.
func ValidateJoinKey(key string) error {
	if !joinKeyPattern.MatchString(key) {
		return ErrInvalidJoinKey
	}
	return nil
}

// VerifySuppliedSubject cross-checks an optional supplied subject against the
// adapter's verified one, and returns the verified subject. It never trims,
// canonicalizes, infers or falls back: an omitted value means "use verified";
// an explicit value must be well-formed and byte-equal. Each adapter validates
// its own native identity format before calling this.
func VerifySuppliedSubject(verified string, supplied *string) (string, error) {
	if verified == "" {
		return "", ErrSubjectNotVerified
	}
	if supplied == nil {
		return verified, nil
	}
	value := *supplied
	if value == "" || len(value) > maxSuppliedSubjectBytes || strings.TrimSpace(value) != value {
		return "", ErrInvalidSuppliedSubject
	}
	if value != verified {
		return "", ErrSubjectMismatch
	}
	return verified, nil
}
