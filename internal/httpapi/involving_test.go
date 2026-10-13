package httpapi

import (
	"net/http"
	"net/url"
	"testing"
)

func TestMessageInvolvingFilterHTTP(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, humanID := bootstrapOperator(t, fixture, true)
	parsed, err := messageFilterFromRequest(mustInvolvingRequest(t, "/v1/messages?involving_member_id="+url.QueryEscape(humanID)+"&at_or_before_sequence=10000&limit=2"))
	if err != nil || parsed.InvolvingMemberID != humanID || parsed.AtOrBeforeSequence == nil || parsed.Limit != 2 {
		t.Fatalf("parsed = %+v, %v", parsed, err)
	}
	response := fixture.request(http.MethodGet, "/v1/messages?involving_member_id="+humanID, "", handle, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("valid filter status=%d body=%s", response.Code, response.Body.String())
	}
	for _, query := range []string{"involving_member_id=invalid", "involving_member_id=" + humanID + "&involving_member_id=" + humanID} {
		response := fixture.request(http.MethodGet, "/v1/messages?"+query, "", handle, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid filter status=%d body=%s", response.Code, response.Body.String())
		}
	}
}

func mustInvolvingRequest(t *testing.T, path string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return request
}
