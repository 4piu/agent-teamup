package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOwnBridgeErrorTextBoundary(t *testing.T) {
	for _, c := range []struct{ name, input, want string }{
		{"whole character", "  " + strings.Repeat("a", 511) + "😀 tail  ", strings.Repeat("a", 511)},
		{"trim after cut", "  " + strings.Repeat("a", 510) + " 😀 tail  ", strings.Repeat("a", 510)},
		{"short trim", "  reason  ", "reason"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := encodeBridgeResult(Frame{Version: 2, Kind: "request", ID: "error"}, func(context.Context, string, json.RawMessage) (any, error) { return nil, errors.New(c.input) }, context.Background())
			if got.Error == nil || got.Error.Message != c.want || !utf8.ValidString(got.Error.Message) {
				t.Fatalf("response=%+v want=%q", got.Error, c.want)
			}
		})
	}
}
