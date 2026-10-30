package storage

import "testing"

// P5-1 R-16/R-19: rebuilding members preserves references and member data;
// the room identity exists once and each member has at most one mail channel.
func TestPrivateMailMigration(t *testing.T) {
	for _, populated := range []bool{false, true} {
		name := "fresh"
		if populated {
			name = "populated"
		}
		t.Run(name, func(t *testing.T) {
			path := privateDBPath(t)
			if populated {
				old, err := OpenWithOptions(testProjectA, path, Options{Migrations: migrationPrefixFS(t, 39)})
				if err != nil {
					t.Fatal(err)
				}
				insertAgentMember(t, old.DB(), testMemberA, "preserved agent")
				mustExec(t, old.DB(), `UPDATE members SET avatar_seed='seed', authority_epoch=3 WHERE member_id=?`, testMemberA)
				mustExec(t, old.DB(), `INSERT INTO channels(channel_id,name,created_at_us,updated_at_us) VALUES(?,'preserved',1,1)`, testChannelA)
				mustExec(t, old.DB(), `INSERT INTO channel_cohort_members(channel_id,member_id,added_at_us) VALUES(?,?,1)`, testChannelA, testMemberA)
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
			}
			current := openMigrationTestStore(t, testProjectA, path)
			db := current.DB()
			assertSingleInt(t, db, `SELECT count(*) FROM members WHERE kind='system' AND display_name='Teamup' AND status='active'`, 1)
			assertSingleInt(t, db, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
			assertPragma(t, db, "foreign_keys", 1)
			if populated {
				assertSingleText(t, db, `SELECT display_name FROM members WHERE member_id='`+testMemberA+`'`, "preserved agent")
				assertSingleText(t, db, `SELECT avatar_seed FROM members WHERE member_id='`+testMemberA+`'`, "seed")
				assertSingleInt(t, db, `SELECT authority_epoch FROM members WHERE member_id='`+testMemberA+`'`, 3)
				assertSingleInt(t, db, `SELECT count(*) FROM agent_members WHERE member_id='`+testMemberA+`'`, 1)
				assertSingleInt(t, db, `SELECT count(*) FROM channel_cohort_members WHERE member_id='`+testMemberA+`'`, 1)
				assertSingleText(t, db, `SELECT kind FROM channels WHERE channel_id='`+testChannelA+`'`, "room")
			} else {
				insertAgentMember(t, db, testMemberA, "fresh agent")
			}
			mustExec(t, db, `INSERT INTO channels(channel_id,name,created_at_us,updated_at_us,kind,private_member_id) VALUES('chn_00000000000000000000000004','private',1,1,'private_mail',?)`, testMemberA)
			expectConstraint(t, db, `INSERT INTO channels(channel_id,name,created_at_us,updated_at_us,kind,private_member_id) VALUES('chn_00000000000000000000000008','duplicate',1,1,'private_mail',?)`, testMemberA)
			expectConstraint(t, db, `INSERT INTO channels(channel_id,name,created_at_us,updated_at_us,kind,private_member_id) VALUES('chn_0000000000000000000000000c','missing',1,1,'private_mail',?)`, testMemberB)
			expectConstraint(t, db, `INSERT INTO channels(channel_id,name,created_at_us,updated_at_us,kind) VALUES('chn_0000000000000000000000000g','invalid',1,1,'other')`)
			if err := current.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := openTestStore(t, testProjectA, path)
			assertSingleInt(t, reopened.DB(), `SELECT count(*) FROM members WHERE kind='system'`, 1)
			assertSingleInt(t, reopened.DB(), `SELECT count(*) FROM pragma_foreign_key_check`, 0)
		})
	}
}
