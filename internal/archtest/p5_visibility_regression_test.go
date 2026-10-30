package archtest

import "testing"

func TestP5ChannelReadGuardRegression(t *testing.T) {
	for _, tc := range []struct {
		name, path, source string
		wantBad            bool
	}{
		{"unqualified helper", "helper.go", "package chat; func query() string { return `SELECT kind FROM channels LIMIT 1` }", true},
		{"unqualified predicate", "helper.go", "package chat; const query = `SELECT channel_id FROM channels WHERE kind = 'private_mail'`", true},
		{"case and whitespace", "helper.go", "package chat; const query = `select\n kind\n from\tchannels`", true},
		{"qualified helper", "helper.go", "package chat; const query = `SELECT c.kind FROM channels c`", true},
		{"member kind", "helper.go", "package chat; const query = `SELECT kind FROM members`", false},
		{"joined member kind", "helper.go", "package chat; const query = `SELECT m.kind FROM members m JOIN channels c ON c.channel_id=?`", false},
		{"channel hydration", "channels.go", "package chat; const channelSelect = `SELECT channel_id, kind, private_member_id FROM channels`", false},
		{"other channel constant", "channels.go", "package chat; const query = `SELECT kind FROM channels`", true},
		{"rule owner", "visibility.go", "package chat; const query = `SELECT kind FROM channels`", false},
		{"test fixture", "helper_test.go", "package chat; const query = `SELECT kind FROM channels`", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, err := p5ChannelReadViolations(tc.path, []byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(bad) > 0; got != tc.wantBad {
				t.Fatalf("guard rejected=%v, want %v; violations=%v", got, tc.wantBad, bad)
			}
		})
	}
}
