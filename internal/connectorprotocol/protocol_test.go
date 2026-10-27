package connectorprotocol

import "testing"

func TestBuildProtocolOverride(t *testing.T) {
	original := BuildProtocol
	t.Cleanup(func() { BuildProtocol = original })
	BuildProtocol = "2"
	if got := Current(); got != 2 {
		t.Fatalf("Current() = %d, want 2", got)
	}
	BuildProtocol = "invalid"
	if got := Current(); got != 0 {
		t.Fatalf("invalid Current() = %d, want 0", got)
	}
}
