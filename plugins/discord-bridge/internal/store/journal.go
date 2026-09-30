package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maximumCanonicalRequestBytes  = 64 << 10
	maximumInteractionResultBytes = 2000
	maximumFailureBytes           = 1024
	maximumOutboundPayloadBytes   = 2000
	maximumPendingPage            = 100
)

var (
	ErrChannelDeleted       = errors.New("Teamup channel has been deleted")
	ErrChannelDeleting      = errors.New("Teamup channel is being deleted")
	discordIDPattern        = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	messageIDPattern        = regexp.MustCompile(`^msg_[0-9a-hjkmnp-tv-z]{26}$`)
	channelIDPattern        = regexp.MustCompile(`^chn_[0-9a-hjkmnp-tv-z]{26}$`)
	idempotencyKeyPattern   = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)
	digestPattern           = regexp.MustCompile(`^[0-9a-f]{64}$`)
	noncePattern            = regexp.MustCompile(`^tu_[0-9a-f]{22}$`)
	discordMessageIDPattern = discordIDPattern
)

type InteractionState string

const (
	InteractionPending   InteractionState = "pending"
	InteractionExecuting InteractionState = "executing"
	InteractionSucceeded InteractionState = "succeeded"
	InteractionFailed    InteractionState = "failed"
)

type InteractionInput struct {
	InteractionID  string
	RequestJSON    []byte
	RequestDigest  string
	IdempotencyKey string
}

type InteractionRecord struct {
	InteractionID   string
	RequestJSON     []byte
	RequestDigest   string
	IdempotencyKey  string
	State           InteractionState
	TeamupMessageID string
	Result          string
	Failure         string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type OutboundState string

const (
	OutboundPending        OutboundState = "pending"
	OutboundExecuting      OutboundState = "executing"
	OutboundSucceeded      OutboundState = "succeeded"
	OutboundOutcomeUnknown OutboundState = "outcome_unknown"
	OutboundFailed         OutboundState = "failed"
)

type OutboundInput struct {
	TeamupMessageID  string
	ChannelID        string
	AcceptedSequence int64
	Payload          string
	Nonce            string
}

type OutboundRecord struct {
	TeamupMessageID  string
	ChannelID        string
	AcceptedSequence int64
	Payload          string
	Nonce            string
	State            OutboundState
	DiscordMessageID string
	Failure          string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func (store *Store) migrateJournalV2(ctx context.Context) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
CREATE TABLE interaction_journal (
  interaction_id TEXT PRIMARY KEY
    CHECK (length(interaction_id) BETWEEN 1 AND 20 AND interaction_id NOT GLOB '*[^0-9]*' AND substr(interaction_id, 1, 1) != '0'),
  request_json BLOB NOT NULL
    CHECK (length(request_json) BETWEEN 2 AND 65536 AND json_valid(request_json) AND json_type(request_json) = 'object'),
  request_digest TEXT NOT NULL
    CHECK (length(request_digest) = 64 AND request_digest = lower(request_digest) AND request_digest NOT GLOB '*[^0-9a-f]*'),
  idempotency_key TEXT NOT NULL
    CHECK (length(CAST(idempotency_key AS BLOB)) BETWEEN 1 AND 128 AND idempotency_key NOT GLOB '*[^A-Za-z0-9._~-]*'),
  state TEXT NOT NULL CHECK (state IN ('pending', 'executing', 'succeeded', 'failed')),
  teamup_message_id TEXT,
  result TEXT NOT NULL DEFAULT '' CHECK (length(CAST(result AS BLOB)) <= 2000),
  failure TEXT NOT NULL DEFAULT '' CHECK (length(CAST(failure AS BLOB)) <= 1024),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  CHECK (
    (state IN ('pending', 'executing') AND teamup_message_id IS NULL AND result = '' AND failure = '') OR
    (state = 'succeeded' AND teamup_message_id IS NOT NULL AND result != '' AND failure = '') OR
    (state = 'failed' AND teamup_message_id IS NULL AND result != '' AND failure != '')
  )
) STRICT;
CREATE TABLE outbound_journal (
  teamup_message_id TEXT PRIMARY KEY
    CHECK (length(teamup_message_id) = 30 AND substr(teamup_message_id, 1, 4) = 'msg_' AND substr(teamup_message_id, 5) NOT GLOB '*[^0-9a-hjkmnp-tv-z]*'),
  channel_id TEXT NOT NULL
    CHECK (length(channel_id) = 30 AND substr(channel_id, 1, 4) = 'chn_' AND substr(channel_id, 5) NOT GLOB '*[^0-9a-hjkmnp-tv-z]*'),
  accepted_sequence INTEGER NOT NULL CHECK (accepted_sequence > 0),
  payload TEXT NOT NULL CHECK (length(CAST(payload AS BLOB)) BETWEEN 1 AND 2000),
  nonce TEXT NOT NULL UNIQUE
    CHECK (length(nonce) = 25 AND substr(nonce, 1, 3) = 'tu_' AND substr(nonce, 4) NOT GLOB '*[^0-9a-f]*'),
  state TEXT NOT NULL CHECK (state IN ('pending', 'executing', 'succeeded', 'outcome_unknown', 'failed')),
  discord_message_id TEXT,
  failure TEXT NOT NULL DEFAULT '' CHECK (length(CAST(failure AS BLOB)) <= 1024),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  CHECK (
    (state IN ('pending', 'executing') AND discord_message_id IS NULL AND failure = '') OR
    (state = 'succeeded' AND discord_message_id IS NOT NULL AND failure = '') OR
    (state IN ('outcome_unknown', 'failed') AND discord_message_id IS NULL AND failure != '')
  )
) STRICT;
CREATE INDEX outbound_journal_pending_idx
  ON outbound_journal(state, accepted_sequence, teamup_message_id);
CREATE INDEX outbound_journal_channel_idx
  ON outbound_journal(channel_id, state);
CREATE TABLE channel_delete_intents (
  channel_id TEXT PRIMARY KEY
    CHECK (length(channel_id) = 30 AND substr(channel_id, 1, 4) = 'chn_' AND substr(channel_id, 5) NOT GLOB '*[^0-9a-hjkmnp-tv-z]*'),
  last_accepted_sequence INTEGER NOT NULL CHECK (last_accepted_sequence >= 0),
  created_at TEXT NOT NULL
) STRICT;
CREATE TABLE channel_delete_tombstones (
  channel_id TEXT PRIMARY KEY
    CHECK (length(channel_id) = 30 AND substr(channel_id, 1, 4) = 'chn_' AND substr(channel_id, 5) NOT GLOB '*[^0-9a-hjkmnp-tv-z]*'),
  deleted_at TEXT NOT NULL
) STRICT;
PRAGMA user_version=2;
`); err != nil {
		return fmt.Errorf("apply state migration 2: %w", err)
	}
	return tx.Commit()
}

// recoverInterruptedEffects makes the process boundary explicit. A Teamup
// create can be replayed under the same core idempotency key, while a Discord
// create that may have started cannot be retried after restart.
func (store *Store) recoverInterruptedEffects(ctx context.Context) error {
	now := formatTime(time.Now().UTC())
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE interaction_journal
SET state = 'pending', updated_at = ? WHERE state = 'executing'`, now); err != nil {
		return fmt.Errorf("recover interrupted Teamup request: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE outbound_journal
SET state = 'outcome_unknown', failure = 'bridge process ended after the Discord request may have begun', updated_at = ?
WHERE state = 'executing'`, now); err != nil {
		return fmt.Errorf("recover interrupted Discord request: %w", err)
	}
	return tx.Commit()
}

// ClaimInteraction durably records the exact Teamup request and atomically
// claims it for execution. A duplicate concurrent caller receives claimed=false.
func (store *Store) ClaimInteraction(ctx context.Context, input InteractionInput) (InteractionRecord, bool, error) {
	if store == nil || store.db == nil {
		return InteractionRecord{}, false, errors.New("store is closed")
	}
	if err := validateInteractionInput(input); err != nil {
		return InteractionRecord{}, false, err
	}
	var request struct {
		ChannelID string `json:"channel_id"`
	}
	if err := json.Unmarshal(input.RequestJSON, &request); err != nil {
		return InteractionRecord{}, false, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return InteractionRecord{}, false, err
	}
	defer tx.Rollback()
	if request.ChannelID != "" {
		if err := checkChannelAdmission(ctx, tx, request.ChannelID, true); err != nil {
			return InteractionRecord{}, false, err
		}
	}
	now := formatTime(time.Now().UTC())
	result, err := tx.ExecContext(ctx, `INSERT INTO interaction_journal(
interaction_id, request_json, request_digest, idempotency_key, state, created_at, updated_at)
VALUES(?, ?, ?, ?, 'executing', ?, ?) ON CONFLICT(interaction_id) DO NOTHING`,
		input.InteractionID, input.RequestJSON, input.RequestDigest, input.IdempotencyKey, now, now)
	if err != nil {
		return InteractionRecord{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return InteractionRecord{}, false, err
	}
	record, err := loadInteraction(ctx, tx, input.InteractionID)
	if err != nil {
		return InteractionRecord{}, false, err
	}
	if record.RequestDigest != input.RequestDigest || record.IdempotencyKey != input.IdempotencyKey || string(record.RequestJSON) != string(input.RequestJSON) {
		return InteractionRecord{}, false, errors.New("Discord interaction was reused with a different Teamup request")
	}
	claimed := inserted == 1
	if !claimed && record.State == InteractionPending {
		updated, err := tx.ExecContext(ctx, `UPDATE interaction_journal SET state = 'executing', updated_at = ?
WHERE interaction_id = ? AND state = 'pending'`, now, input.InteractionID)
		if err != nil {
			return InteractionRecord{}, false, err
		}
		count, err := updated.RowsAffected()
		if err != nil {
			return InteractionRecord{}, false, err
		}
		claimed = count == 1
		if claimed {
			record.State = InteractionExecuting
			record.UpdatedAt, _ = time.Parse(time.RFC3339Nano, now)
		}
	}
	if err := tx.Commit(); err != nil {
		return InteractionRecord{}, false, err
	}
	return record, claimed, nil
}

func (store *Store) RequeueInteraction(ctx context.Context, interactionID, digest string) error {
	if !discordIDPattern.MatchString(interactionID) || !digestPattern.MatchString(digest) {
		return errors.New("valid interaction ID and request digest are required")
	}
	return store.transitionInteraction(ctx, interactionID, digest, InteractionPending, "", "", "")
}

func (store *Store) CompleteInteraction(ctx context.Context, interactionID, digest string, state InteractionState, teamupMessageID, result, failure string) error {
	if state != InteractionSucceeded && state != InteractionFailed {
		return errors.New("interaction completion must be succeeded or failed")
	}
	if !validBoundedText(result, 1, maximumInteractionResultBytes) || !validBoundedText(failure, 0, maximumFailureBytes) {
		return errors.New("interaction result or failure is invalid")
	}
	if state == InteractionSucceeded {
		if !messageIDPattern.MatchString(teamupMessageID) || failure != "" {
			return errors.New("successful interaction requires one Teamup message and no failure")
		}
	} else if teamupMessageID != "" || failure == "" {
		return errors.New("failed interaction requires a failure and no Teamup message")
	}
	return store.transitionInteraction(ctx, interactionID, digest, state, teamupMessageID, result, failure)
}

func (store *Store) transitionInteraction(ctx context.Context, interactionID, digest string, state InteractionState, messageID, resultText, failure string) error {
	if store == nil || store.db == nil || !discordIDPattern.MatchString(interactionID) || !digestPattern.MatchString(digest) {
		return errors.New("valid open store, interaction ID, and digest are required")
	}
	result, err := store.db.ExecContext(ctx, `UPDATE interaction_journal
SET state = ?, teamup_message_id = NULLIF(?, ''), result = ?, failure = ?, updated_at = ?
WHERE interaction_id = ? AND request_digest = ? AND state = 'executing'`,
		state, messageID, resultText, failure, formatTime(time.Now().UTC()), interactionID, digest)
	if err != nil {
		return err
	}
	return requireOneTransition(result, "interaction transition was stale or conflicting")
}

func (store *Store) GetInteraction(ctx context.Context, interactionID string) (InteractionRecord, error) {
	if store == nil || store.db == nil || !discordIDPattern.MatchString(interactionID) {
		return InteractionRecord{}, errors.New("valid open store and interaction ID are required")
	}
	return loadInteraction(ctx, store.db, interactionID)
}

func (store *Store) ListPendingInteractions(ctx context.Context, limit int) ([]InteractionRecord, error) {
	if store == nil || store.db == nil || limit < 1 || limit > maximumPendingPage {
		return nil, fmt.Errorf("pending interaction limit must be between 1 and %d", maximumPendingPage)
	}
	rows, err := store.db.QueryContext(ctx, `SELECT interaction_id, request_json, request_digest, idempotency_key, state,
COALESCE(teamup_message_id, ''), result, failure, created_at, updated_at
FROM interaction_journal WHERE state = 'pending'
  AND NOT EXISTS (SELECT 1 FROM channel_delete_intents i
    WHERE i.channel_id = json_extract(interaction_journal.request_json, '$.channel_id'))
  AND NOT EXISTS (SELECT 1 FROM channel_delete_tombstones t
    WHERE t.channel_id = json_extract(interaction_journal.request_json, '$.channel_id'))
ORDER BY created_at, interaction_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []InteractionRecord
	for rows.Next() {
		record, err := scanInteraction(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (store *Store) EnsureOutbound(ctx context.Context, input OutboundInput) (OutboundRecord, bool, error) {
	if store == nil || store.db == nil {
		return OutboundRecord{}, false, errors.New("store is closed")
	}
	if err := validateOutboundInput(input); err != nil {
		return OutboundRecord{}, false, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	defer tx.Rollback()
	if err := checkChannelAdmission(ctx, tx, input.ChannelID, false); err != nil {
		return OutboundRecord{}, false, err
	}
	now := formatTime(time.Now().UTC())
	result, err := tx.ExecContext(ctx, `INSERT INTO outbound_journal(
teamup_message_id, channel_id, accepted_sequence, payload, nonce, state, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, 'pending', ?, ?) ON CONFLICT(teamup_message_id) DO NOTHING`,
		input.TeamupMessageID, input.ChannelID, input.AcceptedSequence, input.Payload, input.Nonce, now, now)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return OutboundRecord{}, false, err
	}
	record, err := loadOutbound(ctx, tx, input.TeamupMessageID)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	if record.ChannelID != input.ChannelID || record.AcceptedSequence != input.AcceptedSequence || record.Payload != input.Payload || record.Nonce != input.Nonce {
		return OutboundRecord{}, false, errors.New("Teamup message was reused with different Discord output")
	}
	if err := tx.Commit(); err != nil {
		return OutboundRecord{}, false, err
	}
	return record, inserted == 1, nil
}

func (store *Store) ClaimOutbound(ctx context.Context, messageID string) (OutboundRecord, bool, error) {
	if store == nil || store.db == nil || !messageIDPattern.MatchString(messageID) {
		return OutboundRecord{}, false, errors.New("valid open store and Teamup message ID are required")
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	defer tx.Rollback()
	var channelID string
	if err := tx.QueryRowContext(ctx, `SELECT channel_id FROM outbound_journal WHERE teamup_message_id = ?`, messageID).Scan(&channelID); err != nil {
		return OutboundRecord{}, false, err
	}
	if err := checkChannelAdmission(ctx, tx, channelID, true); err != nil {
		return OutboundRecord{}, false, err
	}
	now := formatTime(time.Now().UTC())
	result, err := tx.ExecContext(ctx, `UPDATE outbound_journal SET state = 'executing', updated_at = ?
WHERE teamup_message_id = ? AND state = 'pending'`, now, messageID)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return OutboundRecord{}, false, err
	}
	record, err := loadOutbound(ctx, tx, messageID)
	if err != nil {
		return OutboundRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return OutboundRecord{}, false, err
	}
	return record, count == 1, nil
}

func (store *Store) CompleteOutbound(ctx context.Context, messageID string, state OutboundState, discordMessageID, failure string) error {
	if store == nil || store.db == nil || !messageIDPattern.MatchString(messageID) {
		return errors.New("valid open store and Teamup message ID are required")
	}
	if state != OutboundSucceeded && state != OutboundOutcomeUnknown && state != OutboundFailed {
		return errors.New("outbound completion state is invalid")
	}
	if !validBoundedText(failure, 0, maximumFailureBytes) {
		return errors.New("outbound failure summary is invalid")
	}
	if state == OutboundSucceeded {
		if !discordMessageIDPattern.MatchString(discordMessageID) || failure != "" {
			return errors.New("successful outbound requires one Discord message ID and no failure")
		}
	} else if discordMessageID != "" || failure == "" {
		return errors.New("unsuccessful outbound requires a failure and no Discord message ID")
	}
	result, err := store.db.ExecContext(ctx, `UPDATE outbound_journal
SET state = ?, discord_message_id = NULLIF(?, ''), failure = ?, updated_at = ?
WHERE teamup_message_id = ? AND state = 'executing'`,
		state, discordMessageID, failure, formatTime(time.Now().UTC()), messageID)
	if err != nil {
		return err
	}
	return requireOneTransition(result, "outbound transition was stale or conflicting")
}

func (store *Store) GetOutbound(ctx context.Context, messageID string) (OutboundRecord, error) {
	if store == nil || store.db == nil || !messageIDPattern.MatchString(messageID) {
		return OutboundRecord{}, errors.New("valid open store and Teamup message ID are required")
	}
	return loadOutbound(ctx, store.db, messageID)
}

func (store *Store) ListPendingOutbounds(ctx context.Context, limit int) ([]OutboundRecord, error) {
	if store == nil || store.db == nil || limit < 1 || limit > maximumPendingPage {
		return nil, fmt.Errorf("pending outbound limit must be between 1 and %d", maximumPendingPage)
	}
	rows, err := store.db.QueryContext(ctx, `SELECT teamup_message_id, channel_id, accepted_sequence, payload, nonce, state,
COALESCE(discord_message_id, ''), failure, created_at, updated_at
FROM outbound_journal WHERE state = 'pending'
  AND NOT EXISTS (SELECT 1 FROM channel_delete_intents i WHERE i.channel_id = outbound_journal.channel_id)
  AND NOT EXISTS (SELECT 1 FROM channel_delete_tombstones t WHERE t.channel_id = outbound_journal.channel_id)
ORDER BY accepted_sequence, teamup_message_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []OutboundRecord
	for rows.Next() {
		record, err := scanOutbound(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

type rowScanner interface{ Scan(...any) error }

func loadInteraction(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, interactionID string) (InteractionRecord, error) {
	row := query.QueryRowContext(ctx, `SELECT interaction_id, request_json, request_digest, idempotency_key, state,
COALESCE(teamup_message_id, ''), result, failure, created_at, updated_at
FROM interaction_journal WHERE interaction_id = ?`, interactionID)
	return scanInteraction(row)
}

func scanInteraction(row rowScanner) (InteractionRecord, error) {
	var record InteractionRecord
	var created, updated string
	if err := row.Scan(&record.InteractionID, &record.RequestJSON, &record.RequestDigest, &record.IdempotencyKey,
		&record.State, &record.TeamupMessageID, &record.Result, &record.Failure, &created, &updated); err != nil {
		return InteractionRecord{}, err
	}
	var err error
	if record.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return InteractionRecord{}, errors.New("stored interaction creation time is invalid")
	}
	if record.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return InteractionRecord{}, errors.New("stored interaction update time is invalid")
	}
	return record, nil
}

func loadOutbound(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, messageID string) (OutboundRecord, error) {
	return scanOutbound(query.QueryRowContext(ctx, `SELECT teamup_message_id, channel_id, accepted_sequence, payload, nonce, state,
COALESCE(discord_message_id, ''), failure, created_at, updated_at
FROM outbound_journal WHERE teamup_message_id = ?`, messageID))
}

func scanOutbound(row rowScanner) (OutboundRecord, error) {
	var record OutboundRecord
	var created, updated string
	if err := row.Scan(&record.TeamupMessageID, &record.ChannelID, &record.AcceptedSequence, &record.Payload, &record.Nonce,
		&record.State, &record.DiscordMessageID, &record.Failure, &created, &updated); err != nil {
		return OutboundRecord{}, err
	}
	var err error
	if record.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
		return OutboundRecord{}, errors.New("stored outbound creation time is invalid")
	}
	if record.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated); err != nil {
		return OutboundRecord{}, errors.New("stored outbound update time is invalid")
	}
	return record, nil
}

func validateInteractionInput(input InteractionInput) error {
	if !discordIDPattern.MatchString(input.InteractionID) || !idempotencyKeyPattern.MatchString(input.IdempotencyKey) ||
		!digestPattern.MatchString(input.RequestDigest) || len(input.RequestJSON) < 2 || len(input.RequestJSON) > maximumCanonicalRequestBytes ||
		!json.Valid(input.RequestJSON) || !jsonObject(input.RequestJSON) {
		return errors.New("interaction journal input is invalid")
	}
	digest := sha256.Sum256(input.RequestJSON)
	if hex.EncodeToString(digest[:]) != input.RequestDigest {
		return errors.New("interaction request digest does not match canonical request")
	}
	return nil
}

func jsonObject(value []byte) bool {
	var document any
	if json.Unmarshal(value, &document) != nil {
		return false
	}
	_, ok := document.(map[string]any)
	return ok
}

func validateOutboundInput(input OutboundInput) error {
	if !messageIDPattern.MatchString(input.TeamupMessageID) || !channelIDPattern.MatchString(input.ChannelID) || input.AcceptedSequence < 1 ||
		!noncePattern.MatchString(input.Nonce) || !validBoundedText(input.Payload, 1, maximumOutboundPayloadBytes) {
		return errors.New("outbound journal input is invalid")
	}
	return nil
}

func checkChannelAdmission(ctx context.Context, tx *sql.Tx, channelID string, includeIntent bool) error {
	var deleted int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM channel_delete_tombstones WHERE channel_id = ?`, channelID).Scan(&deleted); err != nil {
		return err
	}
	if deleted != 0 {
		return ErrChannelDeleted
	}
	if includeIntent {
		var deleting int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM channel_delete_intents WHERE channel_id = ?`, channelID).Scan(&deleting); err != nil {
			return err
		}
		if deleting != 0 {
			return ErrChannelDeleting
		}
	}
	return nil
}

func validBoundedText(value string, minimum, maximum int) bool {
	return len(value) >= minimum && len(value) <= maximum && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

func requireOneTransition(result sql.Result, message string) error {
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New(message)
	}
	return nil
}
