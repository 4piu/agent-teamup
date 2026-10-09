// Package evidence issues and resolves report grants: evidence-only
// credentials bound server-side to one admission record (an invocation, C3,
// or a cleanup creator, C2).
//
// A grant stores only the reference to its admission. Its scope (member,
// epoch, generation, correlation) is read from the admission row, which is
// immutable once written, so there is no second copy that could disagree.
// Several grants may be valid for one admission: replaying an admission adds a
// grant and never retires another, because the server cannot tell a lost
// response from a duplicate request while the original reporter still holds
// its grant. All of an admission's grants are retired together when its
// retention ends.
//
// Admission tables are created by the phase that owns them (P2 for
// invocations, P3 for cleanup creators). Each carries the ScopeColumns and
// installs ScopeGuardTriggerSQL. No production code issues grants in P0.
package evidence

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

// Kind names the admission a grant reports on.
type Kind string

const (
	KindInvocation Kind = "invocation"
	KindCreator    Kind = "creator"
)

type admissionSource struct {
	table    string
	idColumn string
}

var sources = map[Kind]admissionSource{
	KindInvocation: {table: "invocations", idColumn: "invocation_id"},
	KindCreator:    {table: "cleanup_creators", idColumn: "creator_id"},
}

// scopeColumns are the columns every admission table carries and never
// changes after insert. Progress and evidence columns are not scope.
var scopeColumns = []string{"member_id", "member_epoch", "generation", "correlation"}

// ScopeColumns returns a copy of the admission scope column names.
func ScopeColumns() []string { return append([]string(nil), scopeColumns...) }

var (
	// ErrUnauthenticated covers an unknown, retired or mismatched grant and a
	// grant whose admission is unavailable. Callers answer it as 401.
	ErrUnauthenticated = errors.New("report grant is not authenticated")
	// ErrAdmissionNotFound is returned by Issue when the admission row does
	// not exist in the caller's transaction.
	ErrAdmissionNotFound = errors.New("report grant admission not found")
)

// Scope is read from the admission row.
type Scope struct {
	MemberID    string
	MemberEpoch int64
	Generation  int64
	Correlation string
}

// Grant is a secret-free view of one report grant.
type Grant struct {
	ID          string
	Kind        Kind
	AdmissionID string
	Revision    int64
	IssuedAt    time.Time
	Scope       Scope
}

const (
	secretPrefix = "tgr_"
	secretBytes  = 32
	secretChars  = 43 // unpadded base64url of secretBytes
	redacted     = "<redacted report grant>"
)

// Secret is a report grant's plaintext. It is returned once by Issue, stored
// only as its SHA-256, and redacted in every formatted or encoded form.
type Secret struct{ value string }

func (s Secret) Value() string                { return s.value }
func (Secret) String() string                 { return redacted }
func (Secret) GoString() string               { return "evidence.Secret{" + redacted + "}" }
func (Secret) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, redacted) }
func (Secret) MarshalJSON() ([]byte, error)   { return []byte(`"` + redacted + `"`), nil }
func (Secret) MarshalText() ([]byte, error)   { return []byte(redacted), nil }
func (s Secret) digest() [sha256.Size]byte    { return sha256.Sum256([]byte(s.value)) }
func (s Secret) valid() bool                  { _, err := ParseSecret(s.value); return err == nil }
func newSecret(raw []byte) Secret {
	return Secret{value: secretPrefix + base64.RawURLEncoding.EncodeToString(raw)}
}
func (k Kind) source() (admissionSource, bool) { source, ok := sources[k]; return source, ok }

// ParseSecret validates the shape of a presented secret. The error never
// includes the value.
func ParseSecret(value string) (Secret, error) {
	if len(value) != len(secretPrefix)+secretChars || !strings.HasPrefix(value, secretPrefix) {
		return Secret{}, ErrUnauthenticated
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value[len(secretPrefix):])
	if err != nil || len(raw) != secretBytes {
		return Secret{}, ErrUnauthenticated
	}
	return Secret{value: value}, nil
}

// Querier is satisfied by *sql.Tx and *sql.DB.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Issue creates a grant for an existing admission row, read in the caller's
// transaction. It takes no scope arguments: the scope is the admission's.
// Earlier grants for the same admission stay valid.
func Issue(ctx context.Context, tx *sql.Tx, kind Kind, admissionID string, now time.Time) (Grant, Secret, error) {
	return issue(ctx, tx, kind, admissionID, now, rand.Reader)
}

func issue(ctx context.Context, tx *sql.Tx, kind Kind, admissionID string, now time.Time, entropy io.Reader) (Grant, Secret, error) {
	source, ok := kind.source()
	if !ok {
		return Grant{}, Secret{}, fmt.Errorf("unknown report grant kind %q", kind)
	}
	scope, err := readScope(ctx, tx, source, admissionID)
	if err != nil {
		return Grant{}, Secret{}, err
	}
	var revision int64
	if err := tx.QueryRowContext(ctx,
		"SELECT coalesce(max(grant_revision), 0) + 1 FROM report_grants WHERE admission_table = ? AND admission_id = ?",
		source.table, admissionID).Scan(&revision); err != nil {
		return Grant{}, Secret{}, fmt.Errorf("read report grant revision: %w", err)
	}
	grantID, err := identity.GenerateFrom("rgr", entropy)
	if err != nil {
		return Grant{}, Secret{}, fmt.Errorf("generate report grant ID: %w", err)
	}
	raw := make([]byte, secretBytes)
	if _, err := io.ReadFull(entropy, raw); err != nil {
		return Grant{}, Secret{}, fmt.Errorf("generate report grant secret: %w", err)
	}
	secret := newSecret(raw)
	digest := secret.digest()
	issuedAt := now.UTC()
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_grants(
grant_id, secret_sha256, kind, admission_table, admission_id, grant_revision, issued_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?)`, grantID, digest[:], string(kind), source.table, admissionID, revision, issuedAt.UnixMicro()); err != nil {
		return Grant{}, Secret{}, fmt.Errorf("insert report grant: %w", err)
	}
	return Grant{ID: grantID, Kind: kind, AdmissionID: admissionID, Revision: revision, IssuedAt: issuedAt, Scope: scope}, secret, nil
}

// Resolve authenticates secret as a grant of kind want and returns it with
// its admission's scope. Every failure is ErrUnauthenticated.
func Resolve(ctx context.Context, q Querier, secret Secret, want Kind) (Grant, error) {
	if _, ok := want.source(); !ok {
		return Grant{}, fmt.Errorf("unknown report grant kind %q", want)
	}
	grant, err := Authenticate(ctx, q, secret)
	if err != nil {
		return Grant{}, err
	}
	if grant.Kind != want {
		return Grant{}, ErrUnauthenticated
	}
	return grant, nil
}

// Authenticate resolves secret as a grant of any kind. Only the evidence
// route uses it, to tell an authenticated grant from any other credential.
func Authenticate(ctx context.Context, q Querier, secret Secret) (Grant, error) {
	if !secret.valid() {
		return Grant{}, ErrUnauthenticated
	}
	digest := secret.digest()
	var grant Grant
	var kind, table string
	var issuedAt int64
	var retiredAt sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT grant_id, kind, admission_table, admission_id, grant_revision, issued_at_us, retired_at_us
FROM report_grants WHERE secret_sha256 = ?`, digest[:]).Scan(
		&grant.ID, &kind, &table, &grant.AdmissionID, &grant.Revision, &issuedAt, &retiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrUnauthenticated
	}
	if err != nil {
		return Grant{}, fmt.Errorf("read report grant: %w", err)
	}
	grant.Kind = Kind(kind)
	grant.IssuedAt = time.UnixMicro(issuedAt).UTC()
	source, ok := grant.Kind.source()
	if retiredAt.Valid || !ok || source.table != table {
		return Grant{}, ErrUnauthenticated
	}
	grant.Scope, err = readScope(ctx, q, source, grant.AdmissionID)
	if errors.Is(err, ErrAdmissionNotFound) {
		return Grant{}, ErrUnauthenticated
	}
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

// RetireAdmission retires every grant of one admission when its retention
// ends. It returns how many grants it retired.
func RetireAdmission(ctx context.Context, tx *sql.Tx, kind Kind, admissionID string, now time.Time) (int64, error) {
	source, ok := kind.source()
	if !ok {
		return 0, fmt.Errorf("unknown report grant kind %q", kind)
	}
	result, err := tx.ExecContext(ctx, `UPDATE report_grants SET retired_at_us = ?
WHERE admission_table = ? AND admission_id = ? AND retired_at_us IS NULL`, now.UTC().UnixMicro(), source.table, admissionID)
	if err != nil {
		return 0, fmt.Errorf("retire report grants: %w", err)
	}
	return result.RowsAffected()
}

func readScope(ctx context.Context, q Querier, source admissionSource, admissionID string) (Scope, error) {
	// Table and column names come only from the fixed sources map.
	query := "SELECT " + strings.Join(scopeColumns, ", ") + " FROM " + source.table + " WHERE " + source.idColumn + " = ?"
	var scope Scope
	err := q.QueryRowContext(ctx, query, admissionID).Scan(&scope.MemberID, &scope.MemberEpoch, &scope.Generation, &scope.Correlation)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Scope{}, ErrAdmissionNotFound
	case err != nil && strings.Contains(err.Error(), "no such table"):
		// The owning phase has not created this admission table yet.
		return Scope{}, ErrAdmissionNotFound
	case err != nil:
		return Scope{}, fmt.Errorf("read report grant admission: %w", err)
	}
	return scope, nil
}

// ScopeGuardTriggerSQL is the trigger an admission table's migration installs
// so that its identity and ScopeColumns never change after insert. Progress
// and evidence columns stay writable.
func ScopeGuardTriggerSQL(kind Kind) (string, error) {
	source, ok := kind.source()
	if !ok {
		return "", fmt.Errorf("unknown report grant kind %q", kind)
	}
	columns := append([]string{source.idColumn}, scopeColumns...)
	changed := make([]string, len(columns))
	for i, column := range columns {
		changed[i] = "NEW." + column + " IS NOT OLD." + column
	}
	return "CREATE TRIGGER " + source.table + "_scope_immutable\n" +
		"BEFORE UPDATE OF " + strings.Join(columns, ", ") + " ON " + source.table + "\n" +
		"WHEN " + strings.Join(changed, " OR ") + "\n" +
		"BEGIN SELECT RAISE(ABORT, '" + source.table + " admission scope is immutable'); END;", nil
}
