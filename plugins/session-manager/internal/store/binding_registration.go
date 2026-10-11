package store

import (
	"context"
	"database/sql"
	"errors"
)

// BindingRegistration keeps the exact core incarnation separately from a
// reservation's immutable original response. Only pre-v11 bindings are legacy.
type BindingRegistration struct {
	BindingID, Origin, MemberID string
	MemberEpoch                 int64
	Registered                  bool
}

func (s *Store) BindingRegistration(ctx context.Context, bindingID string) (BindingRegistration, error) {
	return bindingRegistration(ctx, s.db, bindingID)
}

func bindingRegistration(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, bindingID string) (BindingRegistration, error) {
	var r BindingRegistration
	var member sql.NullString
	var epoch sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT binding_id,origin,registered,member_id,member_epoch FROM binding_registrations WHERE binding_id=?`, bindingID).Scan(&r.BindingID, &r.Origin, &r.Registered, &member, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	r.MemberID, r.MemberEpoch = member.String, epoch.Int64
	return r, err
}

func insertBindingRegistrationTx(ctx context.Context, tx *sql.Tx, bindingID, origin string, reservation *BindingReservation) error {
	r := BindingRegistration{BindingID: bindingID, Origin: origin}
	if reservation != nil {
		r.Registered = true
		r.MemberID, r.MemberEpoch = reservation.RegisteredMemberID, reservation.RegisteredMemberEpoch
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO binding_registrations(binding_id,origin,registered,member_id,member_epoch) VALUES(?,?,?,?,?)`, r.BindingID, r.Origin, r.Registered, nullableIdentity(r.MemberID), nullableEpoch(r.MemberEpoch))
	return err
}

// RecordBindingRegistration permits one unlinked-to-linked transition after a
// claim. It never relinks, changes origin or substitutes an epoch. Legacy rows
// alone can capture their previously unavailable epoch on first confirmation.
func (s *Store) RecordBindingRegistration(ctx context.Context, bindingID, origin, memberID string, memberEpoch int64) error {
	if (memberID == "") != (memberEpoch == 0) || memberEpoch < 0 || (memberID != "" && !reservationMemberPattern.MatchString(memberID)) {
		return ErrIdentity
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if tombstoned, err := bindingTombstonedTx(ctx, tx, bindingID); err != nil {
		return err
	} else if tombstoned {
		return ErrWorkerRemoving
	}
	r, err := bindingRegistration(ctx, tx, bindingID)
	if err != nil {
		return err
	}
	if r.Origin != origin || (r.MemberID != "" && r.MemberID != memberID) || (r.MemberEpoch != 0 && r.MemberEpoch != memberEpoch) {
		return ErrIdentity
	}
	if !r.Registered && origin == "spawn" && memberID != "" {
		return ErrIdentity
	}
	_, err = tx.ExecContext(ctx, `UPDATE binding_registrations SET registered=1,member_id=?,member_epoch=? WHERE binding_id=?`, nullableIdentity(memberID), nullableEpoch(memberEpoch), bindingID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
