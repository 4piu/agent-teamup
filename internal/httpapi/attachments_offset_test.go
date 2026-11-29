package httpapi

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
)

func TestAttachmentListOffset(t *testing.T) {
	f := newMailboxAPIFixture(t)
	var totalBytes, matchingBytes int
	for i := range 60 {
		prefix := "Report"
		if i%3 == 0 {
			prefix = "Notes"
		}
		size := i%5 + 1
		data := bytes.Repeat([]byte("x"), size)
		r := sendFiles(f, f.operator, fmt.Sprintf("offset-%d", i), "x",
			testFile{fmt.Sprintf("%s-%d-a.txt", prefix, i), "", data},
			testFile{fmt.Sprintf("%s-%d-b.txt", prefix, i), "", data})
		if r.Code != http.StatusCreated {
			t.Fatalf("send %d: %d %s", i, r.Code, r.Body.String())
		}
		totalBytes += 2 * size
		if prefix == "Report" {
			matchingBytes += 2 * size
		}
	}

	type page struct {
		Attachments []struct{ ID string } `json:"attachments"`
		NextCursor  *string               `json:"next_cursor"`
		TotalCount  int                   `json:"total_count"`
		TotalBytes  string                `json:"total_bytes"`
	}
	ids := func(value page) []string {
		result := make([]string, 0, len(value.Attachments))
		for _, attachment := range value.Attachments {
			result = append(result, attachment.ID)
		}
		return result
	}
	for _, order := range []string{"size", "newest"} {
		for _, filter := range []struct {
			name, query string
			count, size int
		}{
			{"all", "", 120, totalBytes},
			{"channel", "&channel_id=" + f.channelID, 120, totalBytes},
			{"search", "&channel_id=" + f.channelID + "&q=REPORT", 80, matchingBytes},
		} {
			t.Run(order+"/"+filter.name, func(t *testing.T) {
				const limit = 50
				base := fmt.Sprintf("/v1/attachments?order=%s&limit=%d%s", order, limit, filter.query)
				list := func(suffix string) page {
					t.Helper()
					r := f.api.request(http.MethodGet, base+suffix, "", f.operator, nil)
					if r.Code != http.StatusOK {
						t.Fatalf("list %s: %d %s", suffix, r.Code, r.Body.String())
					}
					var result page
					decodeResponse(t, r, &result)
					if result.TotalCount != filter.count || result.TotalBytes != strconv.Itoa(filter.size) || result.Attachments == nil {
						t.Fatalf("list %s: invalid totals or attachment list: %+v", suffix, result)
					}
					return result
				}
				current := list("")
				var walk []string
				for {
					walk = append(walk, ids(current)...)
					if current.NextCursor == nil {
						break
					}
					if len(current.Attachments) == 0 || len(walk) >= filter.count {
						t.Fatal("unexpected cursor at an empty page or at the total")
					}
					current = list("&cursor=" + url.QueryEscape(*current.NextCursor))
				}
				if len(walk) != filter.count {
					t.Fatalf("cursor walk returned %d attachments, want %d", len(walk), filter.count)
				}

				for _, offset := range []int{0, 50, filter.count - 1, filter.count, 500, 1_000_000} {
					jump := list("&offset=" + strconv.Itoa(offset))
					start, end := min(offset, len(walk)), min(offset+limit, len(walk))
					if want := walk[start:end]; !slices.Equal(ids(jump), want) {
						t.Fatalf("offset %d: ids = %v, want %v", offset, ids(jump), want)
					}
					if (jump.NextCursor != nil) != (end < len(walk)) {
						t.Fatalf("offset %d: unexpected next_cursor presence", offset)
					}
					if jump.NextCursor != nil {
						next := list("&cursor=" + url.QueryEscape(*jump.NextCursor))
						want := walk[end:min(end+limit, len(walk))]
						if !slices.Equal(ids(next), want) {
							t.Fatalf("offset %d continuation: ids = %v, want %v", offset, ids(next), want)
						}
					}
				}
			})
		}
	}

	r := f.api.request(http.MethodGet, "/v1/attachments?order=size&limit=1", "", f.operator, nil)
	var first page
	decodeResponse(t, r, &first)
	if r.Code != http.StatusOK || first.NextCursor == nil {
		t.Fatalf("first page: %d %s", r.Code, r.Body.String())
	}
	for _, suffix := range []string{
		"offset=-1", "offset=1.5", "offset=1000001", "offset=", "offset=%zz", "offset=0&offset=1",
		"offset=0&cursor=", "offset=0&cursor=" + url.QueryEscape(*first.NextCursor),
	} {
		r := f.api.request(http.MethodGet, "/v1/attachments?order=size&"+suffix, "", f.operator, nil)
		var result struct {
			Error struct{ Code string } `json:"error"`
		}
		decodeResponse(t, r, &result)
		if r.Code != http.StatusBadRequest || result.Error.Code != "invalid_request" {
			t.Errorf("%s: got status %d, error code %q, want 400 invalid_request", suffix, r.Code, result.Error.Code)
		}
	}
}
