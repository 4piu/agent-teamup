//go:build linux

package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// liveJoinState is a disposable room's record of explicit joins: the number of
// join intents for a native subject and that member's enrollment revision.
// It detects a join with a NEW key. A replay of an existing key writes nothing,
// so it is invisible here; live tests pair this with a native tool-call trace.
type liveJoinState struct {
	Intents  int64
	Revision int64
}

func readLiveJoinState(t *testing.T, projectPath, namespace, subject string) liveJoinState {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+filepath.Join(projectPath, ".teamup", "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var state liveJoinState
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_join_intents WHERE connector_namespace = ? AND connector_subject_value = ?`,
		namespace, subject).Scan(&state.Intents); err != nil {
		t.Fatalf("read join intents: %v", err)
	}
	if err := database.QueryRowContext(ctx, `SELECT COALESCE(MAX(byoc_enrollment_revision), 0) FROM agent_members
		WHERE connector_namespace = ? AND connector_subject_value = ?`, namespace, subject).Scan(&state.Revision); err != nil {
		t.Fatalf("read enrollment revision: %v", err)
	}
	return state
}
