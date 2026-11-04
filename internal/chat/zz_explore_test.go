package chat

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

func exploreIDs(prefix string, n int) string {
	const alpha = "0123456789abcdefghjkmnpqrstvwxyz"
	s := make([]byte, 26)
	for i := 25; i >= 0; i-- {
		s[i] = alpha[n%32]
		n /= 32
	}
	return prefix + string(s)
}

func TestZZExplore(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("EXPLORE_N"))
	if n == 0 {
		t.Skip()
	}
	room := newRoomFixture(t)
	var agents []string
	for i := 0; i < 30; i++ {
		a, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/x", Value: fmt.Sprint("a", i)}, fmt.Sprint("Agent ", i), "")
		if err != nil {
			t.Fatal(err)
		}
		agents = append(agents, a.ID)
	}
	db := room.store.DB()
	tx, _ := db.Begin()
	chn := room.boot.Global.ID
	for i := 1; i <= n; i++ {
		id := exploreIDs("msg_", i)
		seq := 1000000 + i
		sender := agents[i%29]
		if i > n-10 {
			sender = agents[29]
		}
		text := fmt.Sprintf("message %d word%d", i, i%50)
		if i > n-10 {
			text += " rareword"
		}
		if _, err := tx.Exec(`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,?,?,?,'text/plain',?,'normal',?)`, id, seq, sender, chn, text, i); err != nil {
			t.Fatal(err)
		}
		for k := 1; k <= 2; k++ {
			r := agents[(i+k)%29]
			if i > n-10 {
				r = agents[29]
				if k == 2 {
					continue
				}
			}
			tx.Exec(`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, id, r, seq)
			tx.Exec(`INSERT INTO message_receipts(message_id,member_id,accepted_sequence) VALUES(?,?,?)`, id, r, seq)
		}
		if i%40 == 0 {
			tx.Exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us) VALUES(?,0,0,5,'member',?,'author',1)`, id, agents[7])
		}
		if i > n-5 {
			tx.Exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us) VALUES(?,0,0,5,'member',?,'author',1)`, id, agents[28])
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	member := EventViewer{MemberID: room.boot.Human.ID}
	_ = member
	for name, f := range map[string]MessageFilter{
		"recipient": {RecipientMemberID: agents[29]},
		"sender":    {SenderMemberID: agents[29]},
		"mention":   {MentionsMemberID: agents[28]},
		"involving": {InvolvingMemberID: agents[29]},
		"search":    {Text: "rareword"},
		"plain":     {},
	} {
		f.Limit = 20
		f.Viewer = EventViewer{}
		start := time.Now()
		page, err := room.repo.ListMessages(room.ctx, f)
		t.Logf("%s: %v err=%v n=%d", name, time.Since(start), err, len(page.Messages))
	}
}
