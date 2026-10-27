package management

import (
	"strings"
	"testing"
)

func TestRequiredCoreEntryProtocol(t *testing.T) {
	original := MinEntryProtocol
	t.Cleanup(func() { MinEntryProtocol = original })

	for _, test := range []struct {
		value string
		want  int
	}{
		{value: "1", want: 1},
		{value: "2", want: 2},
	} {
		MinEntryProtocol = test.value
		got, err := RequiredCoreEntryProtocol()
		if err != nil || got != test.want {
			t.Fatalf("RequiredCoreEntryProtocol() with %q = %d, %v; want %d, nil", test.value, got, err, test.want)
		}
	}
}

func TestRequiredCoreEntryProtocolRejectsInvalidBuildValue(t *testing.T) {
	original := MinEntryProtocol
	t.Cleanup(func() { MinEntryProtocol = original })

	for _, value := range []string{"", "zero", "0", "-1"} {
		MinEntryProtocol = value
		if _, err := RequiredCoreEntryProtocol(); err == nil || !strings.Contains(err.Error(), "invalid management.MinEntryProtocol build value") {
			t.Fatalf("RequiredCoreEntryProtocol() with %q error = %v; want visible build-value error", value, err)
		}
	}
}

func TestCurrentCoreKeepsWireMinimumAtOne(t *testing.T) {
	original := MinEntryProtocol
	t.Cleanup(func() { MinEntryProtocol = original })
	MinEntryProtocol = "2"

	if got := CurrentCore(1).MinEntryProtocol; got != 1 {
		t.Fatalf("CurrentCore().MinEntryProtocol = %d; want 1", got)
	}
}
