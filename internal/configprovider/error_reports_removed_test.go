package configprovider

import (
	"strings"
	"testing"
)

// AT-402: error reports go to the built-in project, so the room has no
// setting for them; a stored value is a problem line like any unknown key.
func TestErrorReportsAddressIsNoSettingAnyMore(t *testing.T) {
	_, _, problems := decodeSettings([]byte(`{"format_version":2,"error_reports_address":"https://k@h.example/1"}`))
	if got := strings.Join(lines(problems), "\n"); !strings.Contains(got, "settings.json: error_reports_address: unknown key") {
		t.Fatalf("problems = %q", got)
	}
	for _, e := range EntriesOf(DefaultRoom()) {
		if e.Key == "error_reports_address" || e.Group == "error_reports" {
			t.Fatalf("entry %+v", e)
		}
	}
	if _, ok := keyByName("error_reports_address"); ok {
		t.Fatal("the key is still in the table")
	}
}
