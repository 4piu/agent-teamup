package storage

import (
	"strings"
	"testing"
)

// Deleting one message checks every incoming foreign key. A full scan of the
// answered question batches here is repeated for every row in a purge batch,
// while the room's writer mutex is held. Pin the actual DELETE plan instead of
// asserting a machine-dependent elapsed-time threshold.
func TestMessagePurgeDoesNotScanQuestionBatches(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		name := "fresh"
		if upgrade {
			name = "upgrade"
		}
		t.Run(name, func(t *testing.T) {
			path := privateDBPath(t)
			if upgrade {
				old := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 46))
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
			}
			store := openTestStoreWithMigrations(t, path, migrationPrefixFS(t, 47))
			rows, err := store.DB().Query(`EXPLAIN QUERY PLAN DELETE FROM messages WHERE message_id IN
(SELECT message_id FROM messages WHERE channel_id=? ORDER BY accepted_sequence LIMIT 1000)`, testChannelA)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			found := false
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(detail, "SCAN question_batches") {
					t.Errorf("per-message foreign-key scan in purge plan: %s", detail)
				}
				if strings.Contains(detail, "SEARCH question_batches") && strings.Contains(detail, "reply_message_id=?") {
					found = true
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !found {
				t.Error("purge plan has no indexed question-batch reply lookup")
			}
		})
	}
}
