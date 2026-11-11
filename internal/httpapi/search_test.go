package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMessageSearchFilterExcerptAndQueryBounds(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	handle, humanID := bootstrapOperator(t, fixture, true)
	channels := fixture.request(http.MethodGet, "/v1/channels", "", handle, nil)
	var channelList struct {
		Channels []channelDocument `json:"channels"`
	}
	decodeResponse(t, channels, &channelList)
	globalID := channelList.Channels[0].ID
	for index, text := range []string{"The <b>Café</b> & search index landed", "unrelated note"} {
		body, _ := json.Marshal(map[string]any{"channel_id": globalID, "recipient_member_ids": []string{humanID}, "priority": "normal",
			"content": map[string]string{"format": "text/markdown", "text": text}})
		if sent := fixture.request(http.MethodPost, "/v1/messages", string(body), handle, map[string]string{"Idempotency-Key": "search-" + string(rune('a'+index))}); sent.Code != http.StatusCreated {
			t.Fatalf("send status=%d body=%s", sent.Code, sent.Body.String())
		}
	}
	found := fixture.request(http.MethodGet, "/v1/messages?at_or_before_sequence=1000000&q="+url.QueryEscape("cafe index"), "", handle, nil)
	var page struct {
		Messages []struct {
			Content       struct{ Text string } `json:"content"`
			SearchExcerpt *struct {
				Text      string   `json:"text"`
				Ranges    [][2]int `json:"ranges"`
				CutBefore bool     `json:"cut_before"`
				CutAfter  bool     `json:"cut_after"`
			} `json:"search_excerpt"`
		} `json:"messages"`
	}
	decodeResponse(t, found, &page)
	if !strings.Contains(found.Body.String(), `"search_files":[]`) {
		t.Fatalf("search result lacks search_files: %s", found.Body.String())
	}
	if found.Code != http.StatusOK || len(page.Messages) != 1 || page.Messages[0].SearchExcerpt == nil {
		t.Fatalf("search status=%d body=%s", found.Code, found.Body.String())
	}
	excerpt := page.Messages[0].SearchExcerpt
	runes := []rune(excerpt.Text)
	if excerpt.Text != "The <b>Café</b> & search index landed" || len(excerpt.Ranges) != 2 || string(runes[excerpt.Ranges[0][0]:excerpt.Ranges[0][1]]) != "Café" ||
		string(runes[excerpt.Ranges[1][0]:excerpt.Ranges[1][1]]) != "index" || excerpt.CutBefore || excerpt.CutAfter {
		t.Fatalf("excerpt = %+v", excerpt)
	}
	// Without q, history documents carry no excerpt.
	plain := fixture.request(http.MethodGet, "/v1/messages?limit=5", "", handle, nil)
	if strings.Contains(plain.Body.String(), "search_excerpt") || strings.Contains(plain.Body.String(), "search_files") {
		t.Fatalf("plain history has an excerpt: %s", plain.Body.String())
	}
	for _, q := range []string{"", "   ", "!!!", strings.Repeat("a", 8193)} {
		refused := fixture.request(http.MethodGet, "/v1/messages?q="+url.QueryEscape(q), "", handle, nil)
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("q=%.12q status=%d body=%s", q, refused.Code, refused.Body.String())
		}
	}
	// An 8 KiB query of characters that all need escaping is accepted; the
	// raw bytes are counted before trimming.
	escapeHeavy := strings.Repeat(`"&`, 4096)
	if accepted := fixture.request(http.MethodGet, "/v1/messages?channel_id="+globalID+"&q="+url.QueryEscape(escapeHeavy), "", handle, nil); accepted.Code != http.StatusBadRequest ||
		!strings.Contains(accepted.Body.String(), "no searchable words") {
		t.Fatalf("escape-heavy 8 KiB status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	wordy := strings.Repeat("é ", 2048) + "x"
	if len(wordy) > 8192 {
		t.Fatalf("test query is %d bytes", len(wordy))
	}
	if accepted := fixture.request(http.MethodGet, "/v1/messages?q="+url.QueryEscape(wordy), "", handle, nil); accepted.Code != http.StatusOK {
		t.Fatalf("8 KiB query status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if trailing := fixture.request(http.MethodGet, "/v1/messages?q="+url.QueryEscape(strings.Repeat(" ", 8190)+"abc"), "", handle, nil); trailing.Code != http.StatusBadRequest {
		t.Fatalf("raw length counts spaces: status=%d", trailing.Code)
	}
}
