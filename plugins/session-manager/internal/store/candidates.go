package store

import (
	"context"
	"errors"
	"strings"
)

// Enrollment candidate states. Absence from the result means adoptable.
const (
	CandidateInRoom  = "in_room"
	CandidateAdding  = "adding"
	CandidateRemoved = "removed"
)

// CandidateState is what the store already holds for one native identity.
// MemberID is set only for in_room, and only when the binding has a member.
type CandidateState struct {
	State    string
	MemberID string
}

// EnrollmentCandidateStates reads, in one transaction, the bindings and
// active enroll reservations that hold any of locators under the exact
// adapter and subject namespace: the same identity ReserveBinding refuses.
// A removed binding keeps its locator, so it reads as removed.
func (s *Store) EnrollmentCandidateStates(ctx context.Context, adapterID, subjectNamespace string, locators []string) (map[string]CandidateState, error) {
	result := make(map[string]CandidateState)
	if len(locators) == 0 {
		return result, nil
	}
	if !tokenPattern.MatchString(adapterID) || !namespacePattern.MatchString(subjectNamespace) {
		return nil, errors.New("invalid candidate identity scope")
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(locators)), ",")
	arguments := make([]any, 0, len(locators)+2)
	arguments = append(arguments, adapterID, subjectNamespace)
	for _, locator := range locators {
		arguments = append(arguments, locator)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT native_locator,binding_state,COALESCE(member_id,'') FROM bindings WHERE adapter_id=? AND subject_namespace=? AND native_locator IN (`+placeholders+`) ORDER BY id`, arguments...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var locator, bindingState, member string
		if err := rows.Scan(&locator, &bindingState, &member); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		state := CandidateState{State: CandidateInRoom, MemberID: member}
		switch bindingState {
		case "removing", "removed":
			state = CandidateState{State: CandidateRemoved}
		case "creating":
			state = CandidateState{State: CandidateAdding}
		}
		// A live binding outranks a removed one for the same identity.
		if previous, found := result[locator]; !found || previous.State == CandidateRemoved {
			result[locator] = state
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// The reservation states that hold the native identity index.
	rows, err = tx.QueryContext(ctx, `SELECT native_locator FROM binding_reservations WHERE adapter_id=? AND subject_namespace=? AND native_locator IN (`+placeholders+`) AND state IN ('reserved','registered','launch_attempted','launch_unresolved')`, arguments...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var locator string
		if err := rows.Scan(&locator); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		if previous, found := result[locator]; !found || previous.State == CandidateRemoved {
			result[locator] = CandidateState{State: CandidateAdding}
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}
