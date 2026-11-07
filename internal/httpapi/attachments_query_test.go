package httpapi

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAttachmentListQueryFiltersBeforePaging(t *testing.T) {
	f := newMailboxAPIFixture(t)
	names := []struct {
		name string
		size int
	}{{"Report-A.txt", 5}, {"report-b.TXT", 30}, {"ÉCLAIR.png", 10}, {"notes.txt", 20}, {"report-c.txt", 7}, {"ΣΟΦΟΣ.txt", 3}}
	for index, item := range names {
		r := sendFiles(f, f.operator, fmt.Sprintf("q-%d", index), "x", testFile{item.name, "", bytes.Repeat([]byte("x"), item.size)})
		if r.Code != http.StatusCreated {
			t.Fatalf("send=%d %s", r.Code, r.Body.String())
		}
	}
	type page struct {
		Attachments []attachmentEntryDocument `json:"attachments"`
		NextCursor  *string                   `json:"next_cursor"`
		TotalBytes  string                    `json:"total_bytes"`
		TotalCount  int64                     `json:"total_count"`
	}
	list := func(query string) (int, page) {
		r := f.api.request(http.MethodGet, "/v1/attachments?"+query, "", f.operator, nil)
		var value page
		if r.Code == http.StatusOK {
			decodeResponse(t, r, &value)
		}
		return r.Code, value
	}
	// Case-insensitive substring; totals and pages count matches only.
	var got []string
	cursor := ""
	for {
		query := "order=size&limit=2&q=REPORT"
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		code, value := list(query)
		if code != http.StatusOK || value.TotalCount != 3 || value.TotalBytes != "42" {
			t.Fatalf("page=%d %+v", code, value)
		}
		for _, entry := range value.Attachments {
			got = append(got, entry.FileName)
		}
		if value.NextCursor == nil {
			break
		}
		cursor = *value.NextCursor
	}
	if strings.Join(got, ",") != "report-b.TXT,report-c.txt,Report-A.txt" {
		t.Fatalf("matches=%v", got)
	}
	// Unicode case folding, and the channel filter combines with q.
	if _, value := list("order=newest&q=" + url.QueryEscape("éclair")); value.TotalCount != 1 || value.Attachments[0].FileName != "ÉCLAIR.png" {
		t.Fatalf("unicode=%+v", value)
	}
	if _, value := list("order=newest&channel_id=" + f.channelID + "&q=notes"); value.TotalCount != 1 {
		t.Fatalf("channel=%+v", value)
	}
	// Simple case folding, not lower-casing: final sigma matches capital sigma.
	if _, value := list("order=newest&q=" + url.QueryEscape("σοφος")); value.TotalCount != 1 || value.Attachments[0].FileName != "ΣΟΦΟΣ.txt" {
		t.Fatalf("sigma=%+v", value)
	}
	if code, _ := list("order=size&q=%ff"); code != http.StatusBadRequest {
		t.Fatalf("invalid utf-8: %d", code)
	}
	// No match: an empty page with zero totals. Empty q means no filter.
	if code, value := list("order=size&q=zzz"); code != http.StatusOK || len(value.Attachments) != 0 || value.TotalCount != 0 || value.TotalBytes != "0" || value.NextCursor != nil {
		t.Fatalf("none=%d %+v", code, value)
	}
	if _, value := list("order=size&q="); value.TotalCount != 6 {
		t.Fatalf("empty q=%+v", value)
	}
	// A cursor is valid only with the q it was issued for.
	_, first := list("order=size&limit=1&q=report")
	if first.NextCursor == nil {
		t.Fatal("expected a cursor")
	}
	for _, query := range []string{"order=size&limit=1&q=notes", "order=size&limit=1"} {
		if code, _ := list(query + "&cursor=" + url.QueryEscape(*first.NextCursor)); code != http.StatusBadRequest {
			t.Fatalf("cursor with %q: %d", query, code)
		}
	}
	// 200 characters pass, 201 are refused.
	if code, _ := list("order=size&q=" + strings.Repeat("é", 200)); code != http.StatusOK {
		t.Fatalf("200 chars: %d", code)
	}
	if code, _ := list("order=size&q=" + strings.Repeat("é", 201)); code != http.StatusBadRequest {
		t.Fatalf("201 chars: %d", code)
	}
}
