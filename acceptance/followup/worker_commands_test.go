//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Command admission on existing workers.

func (r *managedRoom) command(member, kind string, args map[string]any) apiResult {
	r.f.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	return r.f.do(http.MethodPost, "/v1/workers/"+member+"/commands", r.owner, map[string]any{"kind": kind, "args": args, "idempotency_key": "worker-command-" + kind + "-" + randomHex32()[:12]})
}

// pause and resume are room kinds, done at
// once whatever the host's state; the member carries mail_paused and never
// Delivery_paused.
func TestWorkerHostPauseResumeRoomKinds(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("model-refusal-worker")
	for _, step := range []struct {
		kind   string
		paused bool
	}{{"pause", true}, {"resume", false}} {
		res := r.command(c.MemberID, step.kind, nil)
		var cmd managedCommand
		res.decode(t, &cmd)
		if res.Status != http.StatusCreated || cmd.State != "done" {
			t.Errorf("%s is a room kind, admitted done at once: %d %s", step.kind, res.Status, res.Body)
		}
		doc := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(doc.Body, &m)
		if string(m["mail_paused"]) != fmt.Sprint(step.paused) {
			t.Errorf("after %s the member's mail_paused is %v: %s", step.kind, step.paused, m["mail_paused"])
		}
		if strings.Contains(string(doc.Body), "delivery_paused") {
			t.Errorf("the member document must carry no delivery_paused field: %s", doc.Body)
		}
	}
	for _, cmd := range r.host.pending() {
		if cmd.Kind == "pause" || cmd.Kind == "resume" {
			t.Errorf("a room kind is never relayed to the host: %+v", cmd)
		}
	}
}

// A host command on an agent the person runs themselves is
// Refused at once with byoc_worker.
func TestWorkerHostHostCommandOnOwnApp(t *testing.T) {
	r := newManagedHostFixture(t)
	id := r.f.enroll("owner-run-command-target", "owner-run-command-target")
	r.f.connect("owner-run-command-target", "owner-run-command-target", nil)
	for _, kind := range []string{"start", "stop", "clear", "compact", "stop_task"} {
		expectRefusal(t, kind+" on an own-app agent", r.command(id, kind, nil), http.StatusConflict, "byoc_worker", "This agent runs outside Teamup. Start or stop it in its own app.")
	}
	expectRefusal(t, "change_model on an own-app agent", r.command(id, "change_model", map[string]any{"model": managedModel, "effort": "medium"}), http.StatusConflict, "byoc_worker", "This agent runs outside Teamup. Start or stop it in its own app.")
}

// Every kind on a removed worker is refused `The worker was
// Removed.`
func TestWorkerHostCommandToRemovedWorker(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("cancel-worker")
	if res := r.command(c.MemberID, "remove", map[string]any{"conversation": "keep"}); res.Status != http.StatusCreated {
		t.Fatalf("remove = %d %s", res.Status, res.Body)
	}
	for _, kind := range []string{"pause", "resume", "start", "stop", "clear", "compact", "stop_task"} {
		expectRefusal(t, kind+" on a removed worker", r.command(c.MemberID, kind, nil), http.StatusConflict, "member_removed", "The worker was removed.")
	}
	expectRefusal(t, "remove again", r.command(c.MemberID, "remove", map[string]any{"conversation": "keep"}), http.StatusConflict, "member_removed", "The worker was removed.")
}

// With the worker's host offline, host kinds are
// refused `The worker's host is offline.`; remove is admitted, the member is
// Dismissed at once and the command stays pending.
func TestWorkerHostHostOffline(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("state-worker")
	r.completeCreate(c)
	rep := r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+c.MemberID, map[string]any{
		"adapter": "claude-stream-json", "state": "running", "sub_state": "idle", "reason": nil, "model": managedModel, "effort": "medium",
		"context": nil, "limits": []any{}, "resumes_at": nil, "background_tasks": 0, "app_process": nil, "reason_detail": nil, "recovering_since": nil, "autocompact": "auto",
	})
	if rep.Status != http.StatusNoContent {
		t.Fatalf("worker report = %d %s", rep.Status, rep.Body)
	}
	r.f.must("plugin", "disable", r.host.pluginID, "--json")
	r.f.waitFor(actionTimeout, func() bool {
		return !strings.Contains(string(r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).Body), r.host.serviceID)
	}, "the host to go offline")
	expectRefusal(t, "stop with the host offline", r.command(c.MemberID, "stop", nil), http.StatusConflict, "host_offline", "The worker's host is offline.")
	res := r.command(c.MemberID, "remove", map[string]any{"conversation": "keep"})
	var cmd managedCommand
	res.decode(t, &cmd)
	if res.Status != http.StatusCreated || cmd.State != "pending" {
		t.Errorf("remove with the host offline is admitted and stays pending: %d %s", res.Status, res.Body)
	}
	var member struct {
		Membership string `json:"membership"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &member)
	if member.Membership == "active" || member.Membership == "" {
		t.Errorf("remove dismisses the member at once, even with the host offline: membership %q", member.Membership)
	}
}

// History is newest first, pages by limit with has_more, and the
// Before cursor continues without repeats.
func TestWorkerHostHistoryOrderAndPaging(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("host-worker")
	ids := []string{c.Command.CommandID}
	for i := 0; i < 4; i++ {
		kind := []string{"pause", "resume"}[i%2]
		var cmd managedCommand
		r.command(c.MemberID, kind, nil).decode(t, &cmd)
		ids = append(ids, cmd.CommandID)
	}
	type page struct {
		Items   []managedCommand `json:"items"`
		HasMore bool             `json:"has_more"`
	}
	var first, second page
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands?limit=3", r.owner, nil).decode(t, &first)
	if len(first.Items) != 3 || !first.HasMore || first.Items[0].CommandID != ids[4] || first.Items[2].CommandID != ids[2] {
		t.Fatalf("first page: want the newest 3 (newest first) with has_more: %+v", first)
	}
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands?limit=3&before="+first.Items[2].CommandID, r.owner, nil).decode(t, &second)
	if len(second.Items) != 2 || second.HasMore || second.Items[0].CommandID != ids[1] || second.Items[1].CommandID != ids[0] {
		t.Errorf("second page: want the remaining 2 (pause, create), has_more false: %+v", second)
	}
}

func (r *managedRoom) reportRunning(h *fakeHost, member string) {
	r.f.t.Helper()
	rep := h.call(http.MethodPut, "/v1/hosts/self/workers/"+member, map[string]any{
		"adapter": "claude-stream-json", "state": "running", "sub_state": "idle", "reason": nil, "model": managedModel, "effort": "medium",
		"context": nil, "limits": []any{}, "resumes_at": nil, "background_tasks": 0, "app_process": nil, "reason_detail": nil, "recovering_since": nil, "autocompact": "auto",
	})
	if rep.Status != http.StatusNoContent {
		r.f.t.Fatalf("worker report from %s = %d %s, want 204", h.pluginID, rep.Status, rep.Body)
	}
}

// completeCreate has the host take the create and report it done, so a
// later loss of the host's session doesn't fail an unfetched create.
func (r *managedRoom) completeCreate(c managedCreated) {
	r.f.t.Helper()
	if !has(r.host, c.Command.CommandID) {
		r.f.t.Fatalf("fixture precondition: the host fetches the create")
	}
	if res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+c.Command.CommandID+":result", map[string]any{"outcome": "done", "text": ""}); res.Status != http.StatusNoContent {
		r.f.t.Fatalf("fixture precondition: create result = %d %s", res.Status, res.Body)
	}
}

func has(h *fakeHost, id string) bool {
	for _, cmd := range h.pending() {
		if cmd.CommandID == id {
			return true
		}
	}
	return false
}

// and: two hosts are both listed; a worker
// reported by the second host has its next command sent there, not to the
// Host that created it.
func TestWorkerHostWorkerMovedToAnotherHost(t *testing.T) {
	r := newManagedHostFixture(t)
	other := r.f.installFakeHost("fu.host2", "Second Host", "claude-stream-json")
	other.report()
	var hosts struct {
		Hosts []struct {
			HostID string `json:"host_id"`
		} `json:"hosts"`
	}
	r.f.do(http.MethodGet, "/v1/hosts", r.owner, nil).decode(t, &hosts)
	if len(hosts.Hosts) != 2 {
		t.Errorf("both connected hosts are listed, got %+v", hosts)
	}
	c := r.create("compact-worker")
	r.reportRunning(r.host, c.MemberID)
	r.reportRunning(other, c.MemberID)
	var stop managedCommand
	r.command(c.MemberID, "stop", nil).decode(t, &stop)
	if !has(other, stop.CommandID) || has(r.host, stop.CommandID) {
		t.Errorf("the next command goes to the host of the latest report (Second Host) only")
	}
	res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+stop.CommandID+":result", map[string]any{"outcome": "done", "text": ""})
	if res.Status != http.StatusConflict || res.code() != "not_this_host: This command was sent to another host." {
		t.Errorf("a result from the host the command wasn't sent to: want 409 not_this_host, got %d %s", res.Status, res.Body)
	}
}

// the host's remove result carries RemoveResult;
// a failed remove may later become done under the same command ID; a failed
// Stop may not.
func TestWorkerHostRemoveResultAndRetry(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("delivery-history-worker")
	r.reportRunning(r.host, c.MemberID)
	var remove managedCommand
	r.command(c.MemberID, "remove", map[string]any{"conversation": "keep"}).decode(t, &remove)
	failed := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+remove.CommandID+":result", map[string]any{
		"outcome": "failed", "text": "Removing delivery-history-worker: the folder is busy", "result": map[string]any{"type": "remove", "conversation": "unchanged", "reason": "the folder is busy"}})
	if failed.Status != http.StatusNoContent {
		t.Fatalf("failed remove result = %d %s", failed.Status, failed.Body)
	}
	done := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+remove.CommandID+":result", map[string]any{
		"outcome": "done", "text": "", "result": map[string]any{"type": "remove", "conversation": "kept"}})
	if done.Status != http.StatusNoContent {
		t.Errorf("for remove only, failed may be replaced by done under the same command: %d %s", done.Status, done.Body)
	}
	var cmd managedCommand
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+remove.CommandID, r.owner, nil).decode(t, &cmd)
	if cmd.State != "done" {
		t.Errorf("the remove ends done: %+v", cmd)
	}
	// Every removal
	// ends with a dismissed member, never an active byoc remnant: dismissal
	// kind remove with the remove's command ID, absent from member lists.
	var dismissal struct {
		Kind      string  `json:"kind"`
		CommandID *string `json:"command_id"`
	}
	if doc := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID+"/dismissal", r.owner, nil); doc.Status != http.StatusOK || json.Unmarshal(doc.Body, &dismissal) != nil ||
		dismissal.Kind != "remove" || dismissal.CommandID == nil || *dismissal.CommandID != remove.CommandID {
		t.Errorf("after the remove, the member's dismissal is kind remove with command %s: %d %s", remove.CommandID, doc.Status, doc.Body)
	}
	var member struct {
		Membership  string  `json:"membership"`
		ControlMode *string `json:"control_mode"`
	}
	if doc := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil); doc.Status != http.StatusOK || json.Unmarshal(doc.Body, &member) != nil ||
		member.Membership != "dismissed" || (member.ControlMode != nil && *member.ControlMode == "byoc") {
		t.Errorf("the removed member is dismissed and never byoc: %d %s", doc.Status, doc.Body)
	}
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID {
			t.Errorf("a removed member never appears in member lists")
		}
	}
	d := r.create("other-history-worker")
	r.reportRunning(r.host, d.MemberID)
	var stop managedCommand
	r.command(d.MemberID, "stop", nil).decode(t, &stop)
	r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+stop.CommandID+":result", map[string]any{"outcome": "failed", "text": "could not stop"})
	again := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+stop.CommandID+":result", map[string]any{"outcome": "done", "text": ""})
	if again.Status != http.StatusConflict || again.code() != "result_conflict: This command already has a different result." {
		t.Errorf("only remove may go failed → done; a stop gives 409 result_conflict, got %d %s", again.Status, again.Body)
	}
}

// a sender without the right over the worker is refused
// `You can't control this worker.`, before every other check.
func TestWorkerHostCommandFromSomeoneNotAllowed(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("model-worker")
	r.f.enroll("owner-run-stop-target", "owner-run-stop-target")
	conn := r.f.connect("owner-run-stop-target", "owner-run-stop-target", nil)
	res := r.f.do(http.MethodPost, "/v1/workers/"+c.MemberID+"/commands", conn.Handle, map[string]any{"kind": "stop", "args": map[string]any{}, "idempotency_key": "stop-owner-run-worker"})
	expectRefusal(t, "stop from a member without the right", res, http.StatusForbidden, "forbidden", "You can't control this worker.")
	for _, cmd := range r.host.pending() {
		if cmd.Kind == "stop" {
			t.Errorf("a refused command never reaches the host: %+v", cmd)
		}
	}
}

// The worker object is null until the first report, then carries
// exactly the interface's fields; its context is the latest report's

func TestWorkerHostWorkerObject(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("empty-worker")
	var before map[string]json.RawMessage
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &before)
	if raw, ok := before["worker"]; !ok || string(raw) != "null" {
		t.Errorf("before the first report the member's worker is null: %s", raw)
	}
	r.reportRunning(r.host, c.MemberID)
	var after map[string]json.RawMessage
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &after)
	var worker map[string]json.RawMessage
	if json.Unmarshal(after["worker"], &worker) != nil {
		t.Fatalf("after the report the member has a worker object: %s", after["worker"])
	}
	want := []string{"activity", "adapter", "autocompact", "context", "effort", "host_id", "limits", "model", "reason", "reason_detail", "reported_at", "resumes_at", "state", "sub_state"}
	var got []string
	for k := range worker {
		got = append(got, k)
	}
	if strings.Join(sorted(got), ",") != strings.Join(want, ",") {
		t.Errorf("the worker object has exactly %v, got %v", want, sorted(got))
	}
	if string(worker["reason_detail"]) != "null" {
		t.Errorf("an ordinary report gives worker.reason_detail null: %s", worker["reason_detail"])
	}
	if string(worker["context"]) != "null" {
		t.Errorf("a report without context gives worker.context null: %s", worker["context"])
	}
	for _, ctx := range []map[string]any{{"used_tokens": 12000, "window_tokens": 200000}, {"used_tokens": 500, "window_tokens": nil}} {
		rep := r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+c.MemberID, map[string]any{
			"adapter": "claude-stream-json", "state": "running", "sub_state": "idle", "reason": nil, "model": managedModel, "effort": "medium",
			"context": ctx, "limits": []any{}, "resumes_at": nil, "background_tasks": 0, "app_process": nil, "reason_detail": nil, "recovering_since": nil, "autocompact": "auto",
		})
		if rep.Status != http.StatusNoContent {
			t.Fatalf("worker report with context = %d %s", rep.Status, rep.Body)
		}
		var doc struct {
			Worker struct {
				Context json.RawMessage `json:"context"`
			} `json:"worker"`
		}
		r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &doc)
		wantCtx, _ := json.Marshal(ctx)
		var gotCtx, expCtx any
		_ = json.Unmarshal(doc.Worker.Context, &gotCtx)
		_ = json.Unmarshal(wantCtx, &expCtx)
		if fmt.Sprint(gotCtx) != fmt.Sprint(expCtx) {
			t.Errorf("worker.context is the latest report's %s, got %s", wantCtx, doc.Worker.Context)
		}
	}
}
