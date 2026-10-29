package roomtest

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// ClientRecords supplies opaque, revisioned storage for adapter unit fixtures.
// Explicit route overrides remain in the fixture's handler before this fallback.
type ClientRecords struct {
	mu      sync.Mutex
	records map[string]struct {
		body     string
		revision int64
	}
}

func (records *ClientRecords) RoundTrip(request *http.Request) (*http.Response, bool) {
	if !strings.HasSuffix(request.URL.Path, "/client-record") || request.Method != http.MethodGet && request.Method != http.MethodPut {
		return nil, false
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	if records.records == nil {
		records.records = make(map[string]struct {
			body     string
			revision int64
		})
	}
	record := records.records[request.URL.Path]
	status, body := http.StatusNoContent, ""
	if request.Method == http.MethodGet {
		if record.revision != 0 {
			status, body = http.StatusOK, record.body
		}
	} else if request.Header.Get("Teamup-Revision") != strconv.FormatInt(record.revision, 10) {
		status, body = http.StatusConflict, `{"error":{"code":"revision_conflict"}}`
	} else {
		data, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, false
		}
		record.body, record.revision = string(data), record.revision+1
		records.records[request.URL.Path] = record
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Teamup-Revision": []string{strconv.FormatInt(record.revision, 10)}}, Body: io.NopCloser(strings.NewReader(body))}, true
}
