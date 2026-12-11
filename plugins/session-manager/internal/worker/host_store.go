package worker

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/storage"
	_ "modernc.org/sqlite"
)

// hostDDL is the schema, version 4.
//
//go:embed host-store.sql
var hostDDL string

const hostSchemaVersion = 4

type HostStore struct{ db *sql.DB }

// WorkerRecord is one actor's durable state. Pointer fields preserve SQL NULL.
// Context/quota are observations carried by the actor, not additional storage.
type WorkerRecord struct {
	MemberID, Adapter              string
	SubjectNamespace, SubjectValue *string
	Folder, TemplateID             string
	TemplateJSON                   json.RawMessage
	Model, Effort, AppVersion      *string
	RunSwitch, State               string
	SubState, Reason               *string
	RecoveringSinceUS              *int64
	ResumesAtUS                    *int64
	LaunchNonce                    *string
	Autocompact, LaunchAutocompact *int64
	CreatedAtUS, UpdatedAtUS       int64
}

type operationRecord struct {
	MemberID, CommandID, Kind string
	Args                      json.RawMessage
	Phase                     string
	Steps                     []journalStep
	Snapshot                  json.RawMessage
	Commit                    roomCommit
	FailureText               *string
	StartedAtUS               int64
}

type outcomeRecord struct {
	CommandID, MemberID, Outcome, Text string
	Result                             json.RawMessage
	AckedAtUS                          *int64
	RecordedAtUS                       int64
}

// OpenHostStore creates the current schema in an empty file or opens a store of
// exactly that schema for this room and host; any other shape is refused.
func OpenHostStore(ctx context.Context, path, roomID, hostID string) (*HostStore, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || roomID == "" || hostID == "" {
		return nil, errors.New("absolute host store path and room/host identity are required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := prepareHostStore(path); err != nil {
		return nil, err
	}
	location := storage.SQLiteFileURL(path)
	parameters := url.Values{"mode": {"rw"}, "_pragma": {"foreign_keys(1)", "busy_timeout(5000)", "synchronous(FULL)"}}
	location.RawQuery = parameters.Encode()
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	reject := func(err error) (*HostStore, error) { _ = db.Close(); return nil, err }
	incompatible := func() (*HostStore, error) {
		return reject(fmt.Errorf("The worker store is from an older Teamup. Run the release upgrade first. (%s)", path))
	}
	// These connection settings do not change the schema or switch journal mode
	// before its identity has been checked.
	if _, err := db.ExecContext(ctx, `PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000`); err != nil {
		return reject(err)
	}
	err = initializeHostSchema(ctx, db, roomID, hostID)
	if errors.Is(err, errIncompatibleHostSchema) {
		return incompatible()
	}
	if err != nil {
		return reject(err)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
		return reject(err)
	}
	return &HostStore{db: db}, nil
}

var errIncompatibleHostSchema = errors.New("incompatible host schema")

func initializeHostSchema(ctx context.Context, db *sql.DB, roomID, hostID string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	actual, err := hostSchema(ctx, tx)
	if err != nil {
		return errIncompatibleHostSchema
	}
	if len(actual) == 0 {
		if _, err = tx.ExecContext(ctx, hostDDL); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO meta VALUES(1,?,?,?,?)`, hostSchemaVersion, roomID, hostID, time.Now().UTC().UnixMicro()); err != nil {
			return err
		}
		return tx.Commit()
	}
	var version int
	var room, host string
	if err := tx.QueryRowContext(ctx, `SELECT schema_version,room_id,host_id FROM meta WHERE id=1`).Scan(&version, &room, &host); err != nil || version != hostSchemaVersion || room != roomID || host != hostID {
		return errIncompatibleHostSchema
	}
	reference, err := referenceHostSchema(ctx)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual, reference) {
		return errIncompatibleHostSchema
	}
	return tx.Commit()
}

func referenceHostSchema(ctx context.Context) ([][4]string, error) {
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	defer reference.Close()
	if _, err := reference.ExecContext(ctx, hostDDL); err != nil {
		return nil, err
	}
	return hostSchema(ctx, reference)
}

type schemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func hostSchema(ctx context.Context, db schemaQueryer) ([][4]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT type,name,tbl_name,coalesce(sql,'') FROM sqlite_master ORDER BY type,name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result [][4]string
	for rows.Next() {
		var row [4]string
		if err := rows.Scan(&row[0], &row[1], &row[2], &row[3]); err != nil {
			return nil, err
		}
		row[3] = normalizeSchemaSQL(row[3])
		result = append(result, row)
	}
	return result, rows.Err()
}

// normalizeSchemaSQL reduces a stored table definition to its tokens: it drops
// comments and optional whitespace, and keeps a single space only where two
// tokens would otherwise run together (two words or literals) and between any
// two operator characters, so a spaced and an unspaced pair read the same. So a store whose tables, columns and constraints match
// is accepted whatever comments or layout its definitions were created with,
// while quoted text is kept byte for byte.
func normalizeSchemaSQL(definition string) string {
	const (
		word = iota + 1
		literal
		operator
		punctuation
	)
	var out strings.Builder
	last, pending := 0, false
	emit := func(kind int, text string) {
		if pending && (last == word || last == literal) && (kind == word || kind == literal) ||
			last == operator && kind == operator {
			out.WriteByte(' ')
		}
		out.WriteString(text)
		last, pending = kind, false
	}
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r' }
	isWord := func(c byte) bool {
		return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '$' || c >= 0x80
	}
	for i := 0; i < len(definition); {
		c := definition[i]
		switch {
		case c == '-' && i+1 < len(definition) && definition[i+1] == '-':
			for i < len(definition) && definition[i] != '\n' {
				i++
			}
			pending = true
		case c == '/' && i+1 < len(definition) && definition[i+1] == '*':
			end := strings.Index(definition[i+2:], "*/")
			if end < 0 {
				i = len(definition)
			} else {
				i += 2 + end + 2
			}
			pending = true
		case isSpace(c):
			pending = true
			i++
		case c == '\'' || c == '"' || c == '`' || c == '[':
			closing := c
			if c == '[' {
				closing = ']'
			}
			j := i + 1
			for j < len(definition) {
				if definition[j] == closing {
					if closing != ']' && j+1 < len(definition) && definition[j+1] == closing {
						j += 2
						continue
					}
					j++
					break
				}
				j++
			}
			emit(literal, definition[i:j])
			i = j
		case isWord(c):
			j := i + 1
			for j < len(definition) && isWord(definition[j]) {
				j++
			}
			emit(word, definition[i:j])
			i = j
		case strings.IndexByte("(),;.", c) >= 0:
			emit(punctuation, definition[i:i+1])
			i++
		default:
			emit(operator, definition[i:i+1])
			i++
		}
	}
	return out.String()
}

func (s *HostStore) Close() error { return s.db.Close() }

const workerColumns = `member_id,adapter,subject_namespace,subject_value,folder,template_id,template_json,model,effort,autocompact,launch_autocompact,run_switch,state,sub_state,reason,recovering_since_us,resumes_at_us,launch_nonce,created_at_us,updated_at_us,app_version`

type rowScanner interface{ Scan(...any) error }

func scanWorker(row rowScanner) (WorkerRecord, error) {
	var w WorkerRecord
	var template string
	err := row.Scan(&w.MemberID, &w.Adapter, &w.SubjectNamespace, &w.SubjectValue, &w.Folder, &w.TemplateID, &template, &w.Model, &w.Effort, &w.Autocompact, &w.LaunchAutocompact, &w.RunSwitch, &w.State, &w.SubState, &w.Reason, &w.RecoveringSinceUS, &w.ResumesAtUS, &w.LaunchNonce, &w.CreatedAtUS, &w.UpdatedAtUS, &w.AppVersion)
	w.TemplateJSON = json.RawMessage(template)
	if w.ResumesAtUS != nil && *w.ResumesAtUS == noAutomaticLimitRetry {
		w.ResumesAtUS = nil
	}
	return w, err
}
func (s *HostStore) loadWorker(ctx context.Context, id string) (WorkerRecord, error) {
	return scanWorker(s.db.QueryRowContext(ctx, `SELECT `+workerColumns+` FROM workers WHERE member_id=?`, id))
}
func (s *HostStore) loadWorkers(ctx context.Context) ([]WorkerRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workerColumns+` FROM workers ORDER BY member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkerRecord{}
	for rows.Next() {
		w, err := scanWorker(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}

// A zero timestamp encodes a limited worker waiting for a person in the
// existing host store, whose constraint requires a value for limited rows.
const noAutomaticLimitRetry int64 = 0

func putWorker(ctx context.Context, tx *sql.Tx, w WorkerRecord) error {
	if w.State == "limited" && w.ResumesAtUS == nil {
		at := noAutomaticLimitRetry
		w.ResumesAtUS = &at
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO workers (`+workerColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(member_id) DO UPDATE SET adapter=excluded.adapter,subject_namespace=excluded.subject_namespace,subject_value=excluded.subject_value,
 folder=excluded.folder,template_id=excluded.template_id,template_json=excluded.template_json,model=excluded.model,effort=excluded.effort,autocompact=excluded.autocompact,launch_autocompact=excluded.launch_autocompact,run_switch=excluded.run_switch,state=excluded.state,
 sub_state=excluded.sub_state,reason=excluded.reason,recovering_since_us=excluded.recovering_since_us,resumes_at_us=excluded.resumes_at_us,launch_nonce=excluded.launch_nonce,updated_at_us=excluded.updated_at_us,app_version=excluded.app_version`,
		w.MemberID, w.Adapter, w.SubjectNamespace, w.SubjectValue, w.Folder, w.TemplateID, string(w.TemplateJSON), w.Model, w.Effort, w.Autocompact, w.LaunchAutocompact, w.RunSwitch, w.State, w.SubState, w.Reason, w.RecoveringSinceUS, w.ResumesAtUS, w.LaunchNonce, w.CreatedAtUS, w.UpdatedAtUS, w.AppVersion)
	return err
}
func putOperation(ctx context.Context, tx *sql.Tx, op operationRecord) error {
	steps, err := json.Marshal(op.Steps)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO operation(member_id,command_id,kind,args_json,phase,failure_text,steps_json,snapshot_json,commit_state,started_at_us) VALUES(?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(member_id) DO UPDATE SET phase=excluded.phase,failure_text=excluded.failure_text,steps_json=excluded.steps_json,snapshot_json=excluded.snapshot_json,commit_state=excluded.commit_state
 WHERE operation.command_id=excluded.command_id`, op.MemberID, op.CommandID, op.Kind, string(op.Args), op.Phase, op.FailureText, string(steps), string(op.Snapshot), op.Commit.State, op.StartedAtUS)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("another operation owns this worker")
	}
	return err
}
func (s *HostStore) loadOperation(ctx context.Context, member string) (operationRecord, error) {
	var op operationRecord
	var args, steps, snapshot string
	err := s.db.QueryRowContext(ctx, `SELECT member_id,command_id,kind,args_json,phase,failure_text,steps_json,snapshot_json,commit_state,started_at_us FROM operation WHERE member_id=?`, member).Scan(&op.MemberID, &op.CommandID, &op.Kind, &args, &op.Phase, &op.FailureText, &steps, &snapshot, &op.Commit.State, &op.StartedAtUS)
	if err != nil {
		return op, err
	}
	op.Args = json.RawMessage(args)
	op.Snapshot = json.RawMessage(snapshot)
	if err := json.Unmarshal([]byte(steps), &op.Steps); err != nil {
		return op, err
	}
	return op, nil
}

// save is invoked by the owning actor only. Worker changes and journal marks
// share one transaction, including every local commit point.
func (s *HostStore) save(ctx context.Context, w *WorkerRecord, op *operationRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if w != nil {
		if err := putWorker(ctx, tx, *w); err != nil {
			return err
		}
	}
	if op != nil {
		if err := putOperation(ctx, tx, *op); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func putOutcome(ctx context.Context, tx *sql.Tx, o outcomeRecord) error {
	existing, err := scanOutcome(tx.QueryRowContext(ctx, `SELECT command_id,member_id,outcome,text,result_json,recorded_at_us,acked_at_us FROM outcomes WHERE command_id=?`, o.CommandID))
	if err == nil {
		if existing.MemberID == o.MemberID && existing.Outcome == o.Outcome && existing.Text == o.Text && string(existing.Result) == string(o.Result) {
			return nil
		}
		var kind string
		if e := tx.QueryRowContext(ctx, `SELECT kind FROM operation WHERE command_id=?`, o.CommandID).Scan(&kind); e != nil || kind != "remove" || existing.MemberID != o.MemberID || existing.Outcome != "failed" || o.Outcome != "done" {
			return errors.New("command result conflicts with durable outcome")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var result any
	if o.Result != nil {
		result = string(o.Result)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO outcomes(command_id,member_id,outcome,text,result_json,recorded_at_us,acked_at_us) VALUES(?,?,?,?,?,?,NULL)
 ON CONFLICT(command_id) DO UPDATE SET outcome=excluded.outcome,text=excluded.text,result_json=excluded.result_json,recorded_at_us=excluded.recorded_at_us,acked_at_us=NULL`, o.CommandID, o.MemberID, o.Outcome, o.Text, result, o.RecordedAtUS)
	return err
}
func (s *HostStore) finish(ctx context.Context, w *WorkerRecord, op operationRecord, o outcomeRecord, deleteWorker bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putOutcome(ctx, tx, o); err != nil {
		return err
	}
	if deleteWorker {
		_, err = tx.ExecContext(ctx, `DELETE FROM workers WHERE member_id=?`, op.MemberID)
	} else {
		if w != nil {
			if err := putWorker(ctx, tx, *w); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM operation WHERE member_id=? AND command_id=?`, op.MemberID, op.CommandID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *HostStore) saveOutcome(ctx context.Context, o outcomeRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putOutcome(ctx, tx, o); err != nil {
		return err
	}
	return tx.Commit()
}
func scanOutcome(row rowScanner) (outcomeRecord, error) {
	var o outcomeRecord
	var result sql.NullString
	err := row.Scan(&o.CommandID, &o.MemberID, &o.Outcome, &o.Text, &result, &o.RecordedAtUS, &o.AckedAtUS)
	if result.Valid {
		o.Result = json.RawMessage(result.String)
	}
	return o, err
}
func (s *HostStore) loadOutcome(ctx context.Context, command string) (outcomeRecord, error) {
	return scanOutcome(s.db.QueryRowContext(ctx, `SELECT command_id,member_id,outcome,text,result_json,recorded_at_us,acked_at_us FROM outcomes WHERE command_id=?`, command))
}
func (s *HostStore) loadOutcomes(ctx context.Context, member string) ([]outcomeRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT command_id,member_id,outcome,text,result_json,recorded_at_us,acked_at_us FROM outcomes WHERE member_id=? ORDER BY recorded_at_us,command_id`, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outcomeRecord
	for rows.Next() {
		o, err := scanOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
func (s *HostStore) acknowledgeOutcome(ctx context.Context, o outcomeRecord, now int64) error {
	var result any
	if o.Result != nil {
		result = string(o.Result)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE outcomes SET acked_at_us=coalesce(acked_at_us,?) WHERE command_id=? AND outcome=? AND text=? AND result_json IS ?`, now, o.CommandID, o.Outcome, o.Text, result)
	return err
}

// A pending list must have been fetched strictly after the result ACK. The
// host serializes list fetch/dispatch; each actor prunes only its own outcomes.
// Remove's failed result stays while its cleanup operation is still in flight,
// preserving the first result until the allowed failed-to-done upgrade.
func (s *HostStore) pruneOutcomes(ctx context.Context, member string, fetchedAt int64, pending map[string]bool) error {
	outcomes, err := s.loadOutcomes(ctx, member)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, o := range outcomes {
		if o.AckedAtUS != nil && *o.AckedAtUS < fetchedAt && !pending[o.CommandID] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM outcomes WHERE command_id=? AND acked_at_us=? AND NOT EXISTS(SELECT 1 FROM operation WHERE operation.command_id=outcomes.command_id)`, o.CommandID, *o.AckedAtUS); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *HostStore) loadAllOutcomes(ctx context.Context) ([]outcomeRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT command_id,member_id,outcome,text,result_json,recorded_at_us,acked_at_us FROM outcomes ORDER BY member_id,recorded_at_us,command_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outcomeRecord
	for rows.Next() {
		o, err := scanOutcome(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
