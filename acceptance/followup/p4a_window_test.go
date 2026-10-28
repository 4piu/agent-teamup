//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// P4 A32 slice: pin a member's newest window to the summary watermark while
// other messages arrive. Connector read-ahead and C-34(b) are separate cases.
func TestP4aA32ExclusiveBeforeSequenceWindow(t *testing.T) {
	f, human := p4Room(t)
	agent := f.p4Actor("bounded-window")
	channel := f.channelID(human)
	ids := make([]string, 6)
	for i := range ids {
		ids[i] = f.p4Send(human, channel, []string{agent.id}, fmt.Sprintf("window seed %d", i), "normal")
	}
	baseline := f.p4Page(agent, 0, "", 100)
	if !reflect.DeepEqual(p4IDs(baseline), ids) || baseline.HasMore {
		t.Fatalf("P4A_SETUP_FAILURE: six admitted seed rows must be visible in sequence order: %+v", baseline)
	}
	summary, _ := f.p4Summary(agent, 0)
	D, S := baseline.Messages[1].Sequence, summary.Through
	if summary.Count != 6 || S != baseline.Messages[5].Sequence {
		t.Fatalf("P4A_SETUP_FAILURE: initial summary watermark must be the newest admitted seed: %+v %+v", summary, baseline)
	}
	query := func(before int64, limit int) string {
		return agent.messages() + fmt.Sprintf("?after_sequence=%d&before_sequence=%d&order=newest&limit=%d", D, before, limit)
	}
	decode := func(r p4Reply) p4Page {
		p4Check(t, r, 200, "")
		var page p4Page
		if err := json.Unmarshal(r.body, &page); err != nil {
			t.Fatalf("P4A_PRODUCT_FAILURE: bounded-page JSON: %v", err)
		}
		return page
	}
	check := func(page p4Page, upper int64, want []string, hasMore bool) {
		if !reflect.DeepEqual(p4IDs(page), want) || page.HasMore != hasMore {
			t.Fatalf("P4A_PRODUCT_FAILURE: bounded newest window after=%d before=%d wants ids=%v has_more=%v, got %+v", D, upper, want, hasMore, page)
		}
		for _, message := range page.Messages {
			if message.Sequence <= D || message.Sequence >= upper {
				t.Fatalf("P4A_PRODUCT_FAILURE: exclusive bounds (%d,%d) leaked %+v", D, upper, message)
			}
		}
	}

	// The upper bound names an existing row: that row and D's row must both
	// be excluded. No assumption that message sequences are consecutive.
	exclusive := baseline.Messages[4].Sequence
	r := f.p4Request("GET", query(exclusive, 3), agent.handle, nil, "")
	t.Logf("A32 exclusive-bound request after=%d before=%d status=%d", D, exclusive, r.status)
	check(decode(r), exclusive, []string{ids[3], ids[2]}, false)

	// Four seed rows are in (D,S]; limit3 must choose only the newest three.
	want := []string{ids[5], ids[4], ids[3]}
	check(decode(f.p4Request("GET", query(S+1, 3), agent.handle, nil, "")), S+1, want, true)

	type writeResult struct {
		Reply          p4Reply
		Started, Ended time.Time
	}
	writes := make(chan []byte)
	begun := make(chan time.Time)
	results := make(chan writeResult)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			var body []byte
			select {
			case body = <-writes:
			case <-stop:
				return
			}
			started := time.Now()
			select {
			case begun <- started:
			case <-stop:
				return
			}
			// Fixed valid route/body; report transport/status errors to the
			// parent. No assertions or Fatal calls in this writer goroutine.
			reply := f.p4Request("POST", "/v1/messages", human, body, "")
			result := writeResult{Reply: reply, Started: started, Ended: time.Now()}
			select {
			case results <- result:
			case <-stop:
				return
			}
		}
	}()
	defer func() {
		close(stop)
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("P4A_SETUP_FAILURE: bounded-window writer cleanup did not finish after its 5s transport cap")
		}
	}()

	type observation struct {
		WriteStarted, WriteEnded time.Time
		ReadStarted, ReadEnded   time.Time
		WriteID                  string
		ReturnedIDs              []string
	}
	observations := make([]observation, 0, 16)
	overlaps := 0
	for i := 0; i < 16; i++ {
		body, err := json.Marshal(map[string]any{"channel_id": channel, "recipient_member_ids": []string{agent.id},
			"content": map[string]any{"format": "text/plain", "text": fmt.Sprintf("above pinned S %d", i)}, "priority": "normal"})
		if err != nil {
			t.Fatalf("P4A_SETUP_FAILURE: writer body: %v", err)
		}
		writes <- body
		<-begun
		readStarted := time.Now()
		reply := f.p4Request("GET", query(S+1, 3), agent.handle, nil, "")
		readEnded := time.Now()
		write := <-results
		p4SetupCheck(t, write.Reply, 201, "")
		var admitted struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		if json.Unmarshal(write.Reply.body, &admitted) != nil || admitted.Message.ID == "" {
			t.Fatalf("P4A_SETUP_FAILURE: concurrent write was not admitted: %s", write.Reply.body)
		}
		page := decode(reply)
		check(page, S+1, want, true)
		if write.Started.Before(readEnded) && readStarted.Before(write.Ended) {
			overlaps++
		}
		observations = append(observations, observation{write.Started, write.Ended, readStarted, readEnded, admitted.Message.ID, p4IDs(page)})
	}
	if overlaps == 0 {
		t.Fatal("P4A_SETUP_FAILURE: no client request intervals overlapped; concurrent-arrival precondition not established")
	}
	current, _ := f.p4Summary(agent, 0)
	if current.Count != 22 || current.Through <= S {
		t.Fatalf("P4A_SETUP_FAILURE: sixteen newer rows must exist above pinned S: %+v (S=%d)", current, S)
	}
	newer := f.p4Page(agent, S, "newest", 100)
	wantNewer := make([]string, len(observations))
	for i, row := range observations {
		wantNewer[len(observations)-1-i] = row.WriteID
	}
	if newer.HasMore || !reflect.DeepEqual(p4IDs(newer), wantNewer) {
		t.Fatalf("P4A_SETUP_FAILURE: all concurrent admissions must be visible strictly above S: %+v", newer)
	}
	for _, message := range newer.Messages {
		if message.Sequence <= S {
			t.Fatalf("P4A_SETUP_FAILURE: concurrent admission did not advance above S: %+v", message)
		}
	}
	// Even after all newer arrivals, expanding the limit cannot include D or
	// any row above S. This also checks has_more against the bounded range.
	check(decode(f.p4Request("GET", query(S+1, 100), agent.handle, nil, "")), S+1, []string{ids[5], ids[4], ids[3], ids[2]}, false)
	evidence, err := json.Marshal(map[string]any{"stage": "slice", "after_sequence": D, "summary_through_sequence": S,
		"before_sequence": S + 1, "limit": 3, "overlapping_rounds": overlaps, "newer_summary": current, "rounds": observations})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("A32 pinned-window evidence: %s", evidence)
}
