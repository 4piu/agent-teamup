package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	testProject = "prj_00000000000000000000000000"
	testMember  = "mem_00000000000000000000000000"
	sharedID    = "adm_shared"
)

var testNow = time.Date(2026, 10, 9, 8, 0, 0, 0, time.UTC)

// openGrantStore opens a real store (migration 0009 creates report_grants) and
// adds test-owned admission tables under the real allowlisted names, each with
// the production scope guard.
func openGrantStore(t *testing.T) *sql.DB {
	t.Helper()
	store, err := storage.Open(testProject, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	db := store.DB()
	for _, kind := range []Kind{KindInvocation, KindCreator} {
		source := sources[kind]
		mustExec(t, db, fmt.Sprintf(`CREATE TABLE %s (
    %s TEXT PRIMARY KEY,
    member_id TEXT NOT NULL,
    member_epoch INTEGER NOT NULL,
    generation INTEGER NOT NULL,
    correlation TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'prepared'
) STRICT`, source.table, source.idColumn))
		guard, err := ScopeGuardTriggerSQL(kind)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, guard)
	}
	return db
}

func insertAdmission(t *testing.T, db *sql.DB, kind Kind, id, member string, epoch, generation int64, correlation string) {
	t.Helper()
	source := sources[kind]
	mustExec(t, db, fmt.Sprintf("INSERT INTO %s(%s, member_id, member_epoch, generation, correlation) VALUES(?, ?, ?, ?, ?)",
		source.table, source.idColumn), id, member, epoch, generation, correlation)
}

func mustIssue(t *testing.T, db *sql.DB, kind Kind, admissionID string) (Grant, Secret) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	grant, secret, err := Issue(context.Background(), tx, kind, admissionID, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return grant, secret
}

func issueErr(db *sql.DB, kind Kind, admissionID string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	_, _, err = Issue(context.Background(), tx, kind, admissionID, testNow)
	return err
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func assertUnauthenticated(t *testing.T, err error, what string) {
	t.Helper()
	if !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("%s: error = %v, want ErrUnauthenticated", what, err)
	}
}

// Test 13: Issue reads the scope from the exact admission row.
func TestIssueTakesScopeFromAdmissionRow(t *testing.T) {
	db := openGrantStore(t)
	if err := issueErr(db, KindInvocation, "inv_missing"); !errors.Is(err, ErrAdmissionNotFound) {
		t.Fatalf("missing admission: %v", err)
	}
	insertAdmission(t, db, KindCreator, "crt_only", testMember, 1, 1, "corr-creator")
	if err := issueErr(db, KindInvocation, "crt_only"); !errors.Is(err, ErrAdmissionNotFound) {
		t.Fatalf("admission in the other table: %v", err)
	}
	if err := issueErr(db, Kind("job"), "crt_only"); err == nil {
		t.Fatal("unknown kind was accepted")
	}

	insertAdmission(t, db, KindInvocation, "inv_1", testMember, 3, 7, "corr-1")
	grant, secret := mustIssue(t, db, KindInvocation, "inv_1")
	want := Scope{MemberID: testMember, MemberEpoch: 3, Generation: 7, Correlation: "corr-1"}
	if grant.Scope != want || grant.Revision != 1 || grant.Kind != KindInvocation || grant.AdmissionID != "inv_1" {
		t.Fatalf("issued grant = %+v", grant)
	}
	resolved, err := Resolve(context.Background(), db, secret, KindInvocation)
	if err != nil || resolved.Scope != want || resolved.ID != grant.ID {
		t.Fatalf("resolve = %+v, %v", resolved, err)
	}
}

// Before the owning phase creates its admission table, nothing resolves.
func TestGrantWithoutAdmissionTableIsUnauthenticated(t *testing.T) {
	store, err := storage.Open(testProject, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	db := store.DB()
	if err := issueErr(db, KindInvocation, "inv_1"); !errors.Is(err, ErrAdmissionNotFound) {
		t.Fatalf("issue without admission table: %v", err)
	}
	secret := newSecret(make([]byte, secretBytes))
	digest := secret.digest()
	mustExec(t, db, `INSERT INTO report_grants(grant_id, secret_sha256, kind, admission_table, admission_id, grant_revision, issued_at_us)
VALUES('rgr_00000000000000000000000000', ?, 'invocation', 'invocations', 'inv_1', 1, 1)`, digest[:])
	_, err = Authenticate(context.Background(), db, secret)
	assertUnauthenticated(t, err, "grant without admission table")
}

// Test 14: every rejection, identical IDs across tables, and scope immutability.
func TestResolveRejectsAndNeverCrossesAdmissions(t *testing.T) {
	db := openGrantStore(t)
	ctx := context.Background()
	insertAdmission(t, db, KindInvocation, sharedID, testMember, 1, 1, "corr-invocation")
	insertAdmission(t, db, KindCreator, sharedID, testMember, 2, 5, "corr-creator")
	invocationGrant, invocationSecret := mustIssue(t, db, KindInvocation, sharedID)
	_, creatorSecret := mustIssue(t, db, KindCreator, sharedID)

	unknown := newSecret(bytes.Repeat([]byte{7}, secretBytes))
	_, err := Resolve(ctx, db, unknown, KindInvocation)
	assertUnauthenticated(t, err, "unknown secret")
	_, err = Resolve(ctx, db, Secret{value: "not-a-grant"}, KindInvocation)
	assertUnauthenticated(t, err, "malformed secret")
	_, err = Resolve(ctx, db, invocationSecret, KindCreator)
	assertUnauthenticated(t, err, "invocation grant as creator")
	_, err = Resolve(ctx, db, creatorSecret, KindInvocation)
	assertUnauthenticated(t, err, "creator grant as invocation")

	// Identical admission IDs resolve to their own table's row.
	invocation, err := Resolve(ctx, db, invocationSecret, KindInvocation)
	if err != nil || invocation.Scope.Correlation != "corr-invocation" || invocation.Scope.MemberEpoch != 1 {
		t.Fatalf("invocation grant = %+v, %v", invocation, err)
	}
	creator, err := Resolve(ctx, db, creatorSecret, KindCreator)
	if err != nil || creator.Scope.Correlation != "corr-creator" || creator.Scope.Generation != 5 {
		t.Fatalf("creator grant = %+v, %v", creator, err)
	}

	// Scope columns are immutable; progress columns are not.
	for _, column := range append([]string{"invocation_id"}, ScopeColumns()...) {
		value := any("changed")
		if column == "member_epoch" || column == "generation" {
			value = 99
		}
		if _, err := db.Exec("UPDATE invocations SET "+column+" = ? WHERE invocation_id = ?", value, sharedID); err == nil ||
			!strings.Contains(err.Error(), "scope is immutable") {
			t.Fatalf("update of %s: %v, want the scope guard", column, err)
		}
	}
	mustExec(t, db, "UPDATE invocations SET state = 'submitted' WHERE invocation_id = ?", sharedID)
	columns := ScopeColumns()
	columns[0] = "state"
	if ScopeColumns()[0] != "member_id" {
		t.Fatal("ScopeColumns exposes the package's slice")
	}
	if again, err := Resolve(ctx, db, invocationSecret, KindInvocation); err != nil || again.Scope != invocationGrant.Scope {
		t.Fatalf("after a progress update = %+v, %v", again, err)
	}

	// A deleted admission row, then a retired grant.
	mustExec(t, db, "DELETE FROM cleanup_creators WHERE creator_id = ?", sharedID)
	_, err = Resolve(ctx, db, creatorSecret, KindCreator)
	assertUnauthenticated(t, err, "deleted admission")
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if count, err := RetireAdmission(ctx, tx, KindInvocation, sharedID, testNow); err != nil || count != 1 {
		t.Fatalf("retire = %d, %v", count, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, err = Resolve(ctx, db, invocationSecret, KindInvocation)
	assertUnauthenticated(t, err, "retired grant")
}

// Test 15: secrets are random, stored only as SHA-256, and always redacted.
func TestSecretsAreRandomHashedAndRedacted(t *testing.T) {
	db := openGrantStore(t)
	insertAdmission(t, db, KindInvocation, "inv_1", testMember, 1, 1, "corr")
	first, firstSecret := mustIssue(t, db, KindInvocation, "inv_1")
	_, secondSecret := mustIssue(t, db, KindInvocation, "inv_1")
	value := firstSecret.Value()
	if value == secondSecret.Value() || len(value) != len(secretPrefix)+secretChars || !strings.HasPrefix(value, secretPrefix) {
		t.Fatalf("secrets are not distinct random %d-byte values", secretBytes)
	}
	if _, err := ParseSecret(value); err != nil {
		t.Fatalf("issued secret does not parse: %v", err)
	}

	var stored []byte
	if err := db.QueryRow("SELECT secret_sha256 FROM report_grants WHERE grant_id = ?", first.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(value))
	if !bytes.Equal(stored, digest[:]) {
		t.Fatal("stored digest is not the SHA-256 of the secret")
	}
	var plaintextRows int
	if err := db.QueryRow(`SELECT count(*) FROM report_grants WHERE grant_id = ?1 OR kind = ?1 OR admission_table = ?1
OR admission_id = ?1 OR CAST(secret_sha256 AS TEXT) = ?1`, value).Scan(&plaintextRows); err != nil {
		t.Fatal(err)
	}
	if plaintextRows != 0 {
		t.Fatal("the plaintext secret is stored")
	}

	holder := struct {
		Grant  Grant
		Secret Secret
	}{first, firstSecret}
	encoded, err := json.Marshal(holder)
	if err != nil {
		t.Fatal(err)
	}
	rendered := []string{
		fmt.Sprint(firstSecret), fmt.Sprintf("%v %+v %#v %s %q %x", firstSecret, firstSecret, firstSecret, firstSecret, firstSecret, firstSecret),
		fmt.Sprintf("%v %+v %#v", holder, holder, holder), string(encoded), firstSecret.String(), firstSecret.GoString(),
	}
	_, resolveErr := Resolve(context.Background(), db, newSecret(bytes.Repeat([]byte{9}, secretBytes)), KindCreator)
	_, parseErr := ParseSecret(value + "x")
	rendered = append(rendered, resolveErr.Error(), parseErr.Error())
	for _, text := range rendered {
		if strings.Contains(text, value) || strings.Contains(text, value[len(secretPrefix):]) {
			t.Fatalf("secret leaked in %q", text)
		}
	}
}

// Test 15a: an admission replay adds a grant and never revokes one.
func TestReplayAddsGrantsAndKeepsEarlierOnesThroughCutoff(t *testing.T) {
	db := openGrantStore(t)
	ctx := context.Background()
	mustExec(t, db, `INSERT INTO members(member_id, kind, display_name, status, created_at_us, updated_at_us)
VALUES(?, 'agent', 'Reporter', 'active', 1, 1)`, testMember)
	insertAdmission(t, db, KindInvocation, "inv_1", testMember, 1, 1, "corr")

	// G1 is issued and persisted by the reporter, whose native call is held.
	g1, s1 := mustIssue(t, db, KindInvocation, "inv_1")
	// A duplicate admission request (or a replay after a lost response) issues G2.
	g2, s2 := mustIssue(t, db, KindInvocation, "inv_1")
	if g1.Revision != 1 || g2.Revision != 2 || g1.ID == g2.ID {
		t.Fatalf("revisions = %d, %d", g1.Revision, g2.Revision)
	}
	// The member is cut off. Refusing a further replay is the owning source's
	// check (P2/P3); here the epoch advance must not affect issued grants.
	mustExec(t, db, "UPDATE members SET authority_epoch = authority_epoch + 1 WHERE member_id = ?", testMember)

	// The held call settles late with G1; a restarted reporter uses its stored
	// secret. Both resolve to the same admission and scope.
	for name, secret := range map[string]Secret{"G1": s1, "G2": s2} {
		stored, err := ParseSecret(secret.Value())
		if err != nil {
			t.Fatal(err)
		}
		grant, err := Resolve(ctx, db, stored, KindInvocation)
		if err != nil || grant.AdmissionID != "inv_1" || grant.Scope.MemberEpoch != 1 {
			t.Fatalf("%s after cutoff = %+v, %v", name, grant, err)
		}
	}

	// Retention ends: every grant of the admission is retired together.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if count, err := RetireAdmission(ctx, tx, KindInvocation, "inv_1", testNow.Add(time.Hour)); err != nil || count != 2 {
		t.Fatalf("retire = %d, %v", count, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []Secret{s1, s2} {
		_, err := Resolve(ctx, db, secret, KindInvocation)
		assertUnauthenticated(t, err, "grant after retention")
	}
}
