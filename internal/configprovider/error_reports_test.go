package configprovider

import (
	"strings"
	"testing"
)

// AT-400: error_reports_address is a Sentry DSN or empty; a bad value is a
// problem line and counts as empty.
func TestErrorReportsAddressValidation(t *testing.T) {
	for _, good := range []string{
		"https://abc123@o1.ingest.sentry.io/42",
		"https://0123456789abcdef0123456789abcdef@sentry.example.org/1",
		"https://k@host/9007199254740993",
	} {
		if !ValidErrorReportsAddress(good) {
			t.Errorf("%q refused", good)
		}
	}
	for _, bad := range []string{
		"", "http://k@host/1", "https://host/1", "https://@host/1", "https://k:secret@host/1",
		"https://k@host:8443/1", "https://k@host/1?x=1", "https://k@host/1#f", "https://k@host/",
		"https://k@host", "https://k@host/abc", "https://k@host/1/2", "https://k@host/-1", "https://k@host/1/",
		" https://k@host/1", "https://k@host/1 ", "https://k@ho st/1", "https://k@[::1]/1", "ftp://k@host/1",
		"https://k@host/" + strings.Repeat("1", 21), "https://k@host/1\n", "k@host/1",
	} {
		if ValidErrorReportsAddress(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestErrorReportsAddressLoadsAsProblemAndCountsAsEmpty(t *testing.T) {
	const good = "https://abc123@o1.ingest.sentry.io/42"
	room, saved, problems := decodeSettings([]byte(`{"format_version":2,"error_reports_address":"` + good + `"}`))
	if len(problems) != 0 || room.ErrorReportsAddress != good || !saved["error_reports_address"] || room.Value("error_reports_address") != good {
		t.Fatalf("good = %q %v %v", room.ErrorReportsAddress, saved, lines(problems))
	}
	room, _, problems = decodeSettings([]byte(`{"format_version":2,"error_reports_address":""}`))
	if len(problems) != 0 || room.ErrorReportsAddress != "" {
		t.Fatalf("empty = %q %v", room.ErrorReportsAddress, lines(problems))
	}
	for _, bad := range []string{`"http://abc@host/1"`, `"not a dsn"`, `7`, `null`, `["https://k@h/1"]`} {
		room, saved, problems = decodeSettings([]byte(`{"format_version":2,"error_reports_address":` + bad + `}`))
		if room.ErrorReportsAddress != "" || saved["error_reports_address"] || room.Value("error_reports_address") != "" {
			t.Errorf("%s: counted as %q", bad, room.ErrorReportsAddress)
		}
		if got := strings.Join(lines(problems), "\n"); !strings.Contains(got, "settings.json: error_reports_address: must be") {
			t.Errorf("%s: problems = %q", bad, got)
		}
	}
	entries := EntriesOf(DefaultRoom())
	for _, e := range entries {
		if e.Key == "error_reports_address" {
			if e.Saved != "" || e.Default != "" || e.Group != "error_reports" || e.Unit != "text" || e.Label != "Send error reports to" ||
				e.Meaning != "Where browsers that switched error reports on send them: a Sentry project's DSN. Empty sends nothing." {
				t.Fatalf("entry = %+v", e)
			}
			return
		}
	}
	t.Fatal("no error_reports_address entry")
}

func TestErrorReportsAddressEntryAfterLogsBeforeAdvanced(t *testing.T) {
	group := ""
	var order []string
	for _, e := range EntriesOf(DefaultRoom()) {
		if e.Group != group {
			order = append(order, e.Group)
			group = e.Group
		}
	}
	want := []string{"room", "messages", "delivery", "attachments", "usage", "logs_and_backups", "error_reports", "advanced"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("groups = %v", order)
	}
}
