package worker

import (
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestAutocompactValidation(t *testing.T) {
	rangeCaps := adapter.Capabilities{Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}
	for _, row := range []struct {
		input string
		caps  adapter.Capabilities
		want  *int64
		err   string
	}{
		{`"auto"`, adapter.Capabilities{}, nil, ""},
		{`"auto"`, rangeCaps, nil, ""},
		{`100000`, rangeCaps, int64ptr(100000), ""},
		{`1000000`, rangeCaps, int64ptr(1000000), ""},
		{`150000`, rangeCaps, int64ptr(150000), ""},
		{`1e5`, rangeCaps, int64ptr(100000), ""},
		{`100000.0`, rangeCaps, int64ptr(100000), ""},
		{`150000`, adapter.Capabilities{}, nil, "Codex doesn't let Teamup set when it compacts."},
		{`99999`, rangeCaps, nil, "The auto-compact limit for Codex must be between 100000 and 1000000 tokens."},
		{`1000001`, rangeCaps, nil, "The auto-compact limit for Codex must be between 100000 and 1000000 tokens."},
	} {
		t.Run(row.input+row.err, func(t *testing.T) {
			got, err := ValidateAutocompact(row.caps, "Codex", json.RawMessage(row.input))
			if row.err != "" {
				if err == nil || err.Error() != row.err {
					t.Fatalf("got %v, want %s", err, row.err)
				}
				return
			}
			if err != nil || (got == nil) != (row.want == nil) || got != nil && *got != *row.want {
				t.Fatalf("got %v, %v; want %v", got, err, row.want)
			}
		})
	}
	for _, invalid := range []string{`null`, `"150000"`, `1.5`, `true`, `0`, `-1`, `9223372036854775808`, `{}`, ``} {
		if _, err := ValidateAutocompact(rangeCaps, "Codex", json.RawMessage(invalid)); err == nil {
			t.Errorf("accepted invalid %q", invalid)
		}
	}
}

func int64ptr(n int64) *int64 { return &n }
