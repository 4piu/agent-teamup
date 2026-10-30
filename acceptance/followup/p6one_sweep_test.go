//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"net/http"
	"testing"
)

// Cases for the seam-sweep rulings (Alice msg_a4ydfyd8s44a8dchyqqjf3bfvg,
// dev-notes c6cd7f8): the worker-report refusal order (R-14, D-R17), the
// caller check before every 400 on the command lists (D-R47 step 1), and the
// dismissal 404 body (interface file).

// A well-formed member ID (the last character carries no stray bits) that no
// member has.
const p6UnknownMember = "mem_00000000000000000000000000"

func p6Report(state string, subState any, rebind map[string]any) map[string]any {
	body := map[string]any{
		"adapter": "claude-stream-json", "state": state, "sub_state": subState, "reason": nil, "model": p6Model, "effort": "medium",
		"context": nil, "quota": []any{}, "recovering_since": nil, "autocompact": "auto",
	}
	if rebind != nil {
		body["rebind"] = rebind
	}
	return body
}

func expectHostRefusal(t *testing.T, what string, rep hostReply, status int, code string) {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(rep.Body), &e)
	if rep.Status != status || e.Error.Code != code {
		t.Errorf("%s: want %d %s, got %d %s", what, status, code, rep.Status, rep.Body)
	}
}

// R-14 (as ruled in c6cd7f8): a body the schema refuses (including the
// sub_state rule) is 400 invalid_request before anything else; then an
// unknown member is 404 not_found; then a dismissed member is 409
// member_removed whatever the body carries; only then D-R17, whose first
// check is an undeclared subject namespace: 409 rebind_invalid.
func TestP6R14ReportRefusalOrder(t *testing.T) {
	r := newP6Room(t)
	live := r.create("r14-live")
	r.completeCreate(live)
	gone := r.create("r14-gone")
	r.completeCreate(gone)
	if res := r.command(gone.MemberID, "remove", map[string]any{"conversation": "keep"}); res.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: remove = %d %s", res.Status, res.Body)
	}
	put := func(member string, body map[string]any) hostReply {
		return r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+member, body)
	}
	badSubState := p6Report("stopped", "idle", nil)  // sub_state must be null unless running
	missingSubState := p6Report("running", nil, nil) // running carries idle or busy
	undeclared := map[string]any{"command_id": live.Command.CommandID, "subject": map[string]any{"namespace": "p6-undeclared-ns", "value": "r14"}}

	expectHostRefusal(t, "schema-refused sub_state for an unknown member (400 before 404)", put(p6UnknownMember, badSubState), http.StatusBadRequest, "invalid_request")
	expectHostRefusal(t, "schema-refused sub_state for a dismissed member (400 before 409)", put(gone.MemberID, badSubState), http.StatusBadRequest, "invalid_request")
	expectHostRefusal(t, "running without idle/busy for a live member", put(live.MemberID, missingSubState), http.StatusBadRequest, "invalid_request")
	expectHostRefusal(t, "a valid report about an unknown member", put(p6UnknownMember, p6Report("running", "idle", nil)), http.StatusNotFound, "not_found")
	removed := put(gone.MemberID, p6Report("running", "idle", undeclared))
	expectHostRefusal(t, "a dismissed member with an undeclared rebind (409 member_removed before D-R17)", removed, http.StatusConflict, "member_removed")
	if removed.code() != "member_removed: The worker was removed." {
		t.Errorf("member_removed carries `The worker was removed.`: %s", removed.Body)
	}
	expectHostRefusal(t, "an undeclared rebind namespace on a live member (409, not 400)", put(live.MemberID, p6Report("starting", nil, undeclared)), http.StatusConflict, "rebind_invalid")
}

// D-R47 step 1 (as ruled in c6cd7f8): the caller check runs before every 400;
// a caller that isn't an operator or coordinator gets history 403 forbidden
// and open-commands 200 {items: [], has_more: false}, even with an invalid
// limit or before.
func TestP6DR47CallerBeforeValidation(t *testing.T) {
	r := newP6Room(t)
	c := r.create("dr47-worker")
	_, conn := r.f.connectOrFatal("p6-dr47-agent", "p6-dr47-agent")
	agent := conn.Handle
	for _, q := range []string{"?limit=0", "?limit=abc", "?before=not-a-command", "?unknown=1", "?limit=%zz"} {
		expectRefusal(t, "history "+q+" from an agent session", r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands"+q, agent, nil), http.StatusForbidden, "forbidden", "")
		res := r.f.do(http.MethodGet, "/v1/workers/open-commands"+q, agent, nil)
		var page map[string]json.RawMessage
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &page) != nil || string(page["items"]) != "[]" || string(page["has_more"]) != "false" || len(page) != 2 {
			t.Errorf("open-commands %s from an agent session is 200 {items: [], has_more: false}: %d %s", q, res.Status, res.Body)
		}
	}
	expectRefusal(t, "history of a malformed member ID from an agent session", r.f.do(http.MethodGet, "/v1/workers/not-a-member/commands", agent, nil), http.StatusForbidden, "forbidden", "")
	// The operator still gets the 400s, so the check above is the caller's.
	expectRefusal(t, "history ?limit=0 from the operator", r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands?limit=0", r.owner, nil), http.StatusBadRequest, "invalid_request", "limit is invalid")
}

// Interface file (c6cd7f8): GET /v1/members/{id}/dismissal for an unknown
// member, or one with no dismissal, is the NotFound body exactly:
// {"error":{"code":"not_found","message":"No such worker."}}, no details.
func TestP6DismissalNotFoundBody(t *testing.T) {
	r := newP6Room(t)
	live := r.create("dn-live")
	const want = `{"error":{"code":"not_found","message":"No such worker."}}`
	for what, member := range map[string]string{"a member with no dismissal": live.MemberID, "an unknown member": p6UnknownMember} {
		res := r.f.do(http.MethodGet, "/v1/members/"+member+"/dismissal", r.owner, nil)
		var got, exp any
		if res.Status != http.StatusNotFound || json.Unmarshal(res.Body, &got) != nil || json.Unmarshal([]byte(want), &exp) != nil || !jsonEqual(got, exp) {
			t.Errorf("dismissal of %s: want 404 %s exactly, got %d %s", what, want, res.Status, res.Body)
		}
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
