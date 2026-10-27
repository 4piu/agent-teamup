//go:build acceptance

package p2config

import "testing"

// Bounded table check of the C-2 matcher (A6). It runs no room and no server.
func TestProblemLineMatcher(t *testing.T) {
	type check struct {
		name      string
		out       string
		file, key string
		wantLine  bool // problemLines finds a non-empty line for file
		wantKeyed bool // hasKeyLine finds file+key with a non-empty reason (key != "")
	}
	checks := []check{
		{"key line, unprefixed", "settings.json: idle_timeout_ms: must be at least 10000", "settings.json", "idle_timeout_ms", true, true},
		{"key line, command prefix", "teamup: start server: settings.json: idle_timeout_ms: must be at least 10000", "settings.json", "idle_timeout_ms", true, true},
		{"whole-file line, unprefixed", "settings.json: is not valid JSON: bad", "settings.json", "", true, false},
		{"whole-file line, command prefix", "teamup: start server: settings.json: is not valid JSON: bad", "settings.json", "", true, false},
		{"several lines, one matches", "other: x\nteamup: start server: templates.json: dev.adapter: nope\nsettings.json: k: r", "templates.json", "dev.adapter", true, true},
		{"wrong file", "teamup: start server: templates.json: dev.adapter: nope", "settings.json", "dev.adapter", false, false},
		{"wrong key", "settings.json: idle_timeout_ms: bad", "settings.json", "excerpt_bytes", true, false},
		{"empty reason after key", "settings.json: idle_timeout_ms: ", "settings.json", "idle_timeout_ms", true, false},
		{"empty reason after file", "settings.json: ", "settings.json", "", false, false},
		{"file only as substring", "see settings.json: idle_timeout_ms: bad", "settings.json", "idle_timeout_ms", false, false},
		{"unknown prefix is not stripped", "other prefix: settings.json: idle_timeout_ms: bad", "settings.json", "idle_timeout_ms", false, false},
	}
	for _, c := range checks {
		lines := problemLines(c.out, c.file)
		if got := len(lines) > 0; got != c.wantLine {
			t.Errorf("%s: problemLines found a line = %v, want %v (%v)", c.name, got, c.wantLine, lines)
		}
		if c.key != "" {
			if got := hasKeyLine(lines, c.file, c.key); got != c.wantKeyed {
				t.Errorf("%s: hasKeyLine = %v, want %v", c.name, got, c.wantKeyed)
			}
		}
	}
}
