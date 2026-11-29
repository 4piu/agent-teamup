package antigravityadapter

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("FAKE_AGY") != "" {
		fakeAgy()
		os.Exit(0)
	}
	os.Exit(m.Run())
}
