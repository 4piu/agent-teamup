package buildinfo

import "testing"

func TestCurrent(t *testing.T) {
	got := Current()
	if got.Name != Name {
		t.Fatalf("Name = %q, want %q", got.Name, Name)
	}
	if got.Version == "" || got.Commit == "" || got.BuildTime == "" {
		t.Fatalf("Current() returned an empty field: %#v", got)
	}
}
