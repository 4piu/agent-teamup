//go:build acceptance

package p3storage

import (
	"fmt"
	"strings"
	"testing"
)

func fmtSprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// planned marks a Ready-requires case whose source is not written yet.
type catalogRow struct {
	Case, Contract, Source string
	Coded                  bool
}

// The complete Ready-requires list from contract A8 (17 cases). Coded rows have
// an executable test in cases_test.go; the rest are planned, not claimed.
var catalog = []catalogRow{
	{"A1", "C-1", "TestA1FiveFolderLayout", true},
	{"A3", "C-1", "planned: session-manager store path (needs a running manager)", false},
	{"A7", "A6-4", "TestA7WrongSchemaRefused (room half; session-manager store half planned)", true},
	{"B1", "C-12", "planned", false},
	{"B2", "C-2 C-12", "planned", false},
	{"B4", "C-3", "planned", false},
	{"C1", "C-5", "TestC1NewestConnectionWins", true},
	{"C2", "C-13", "planned: needs a connector that logs the takeover", false},
	{"C5", "C-8", "planned", false},
	{"C7", "C-4", "TestC7OldConnectorRefused", true},
	{"D1", "C-6 C-10", "planned", false},
	{"D2", "C-7", "planned", false},
	{"D3", "C-10", "planned", false},
	{"D4", "A6-4 D7", "planned", false},
	{"E2", "C-6", "planned", false},
	{"E4", "D8", "planned", false},
	{"F1", "C-9", "planned: fake wake recorder", false},
}

func TestCatalogCoversEverySeventeenCasesOnce(t *testing.T) {
	want := strings.Fields("A1 A3 A7 B1 B2 B4 C1 C2 C5 C7 D1 D2 D3 D4 E2 E4 F1")
	if len(catalog) != len(want) {
		t.Fatalf("catalog has %d rows, want %d", len(catalog), len(want))
	}
	for i, id := range want {
		if catalog[i].Case != id {
			t.Fatalf("row %d is %s, want %s", i, catalog[i].Case, id)
		}
	}
}
