//go:build acceptance

package p2config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// caseSpec is the source-controlled execution contract for a P2 case. The
// later heavy-slot run records the exact command, bytes and observed value for
// these fixed oracles; it does not choose new routes or weaken an oracle.
type caseSpec struct {
	ID, Sources, Stage, Actor string
	Route, Fields, Oracle     string
	Timeout                   time.Duration
}

var p2Cases = []caseSpec{
	{"C-1", "I1 I2", "piece", "owner", "teamup server up; teamup config show", "settings.json; format_version=2", "Only settings.json is present; the room starts; show lists defaults for every other section.", actionTimeout},
	{"C-2", "A1 A2", "piece", "owner", "teamup server up", "settings.json; templates.json; plugins/<plugin-id>.json; instructions/room.md; instructions/channels/<channel-id>.md", "Each unparseable, unknown, duplicate, retired, wrong-type, out-of-range, whitespace-only, unreadable, empty or required-key defect stops start; every problem is one <file>: <key>: <reason> line; two bad files report both; no server remains.", actionTimeout},
	{"C-3", "B1 F1", "piece", "owner plus scripted idle connector", "teamup config reload; POST /v1/config:reload", "config.changed {revision, sections}", "Several valid hand edits apply together; output starts Applied configuration <12 hex>. and names each changed key; exactly one config.changed reaches the consumer; no model-starting frame arrives within 20 s.", actionTimeout},
	{"C-4", "B2 B3 J1", "piece", "owner", "teamup config reload; teamup config show", "settings.json first/middle/last invalid positions", "Nothing applied. and every <file>: <key>: <reason> line appear; running values remain old; user-written file bytes remain exact; restart reads the written end state visibly.", actionTimeout},
	{"C-5", "B4", "piece", "owner plus scripted connector", "teamup config reload; POST /v1/config:reload", "revision", "Second unchanged reload prints No changes. Configuration <revision>. and emits no config.changed.", actionTimeout},
	{"C-6", "C1 C2 C3 C5 F1 J1", "piece", "owner plus scripted idle connector", "PUT /v1/config/settings", "{expected_revision, values}; revision; settings.json mode 0600", "A valid multi-key write is atomic on disk, immediately readable, emits one config.changed, survives restart, and starts no model; unknown/wrong/out-of-range values and a read-only folder visibly refuse with file and running value unchanged.", actionTimeout},
	{"C-7", "D1 D2 D3", "piece", "owner", "PUT /v1/config/settings; POST /v1/config:reload", "expected_revision; current file digests", "A same-key, other-key, created-file or deleted-file hand edit makes the write refuse exactly The configuration files were edited. Run teamup config reload first.; bytes stay intact; after reload the write succeeds and keeps both changes.", actionTimeout},
	{"C-8", "D4", "piece", "two owner writers", "GET /v1/config; PUT /v1/config/settings", "expected_revision", "With one revision, first writer wins and second gets The configuration changed. Reload it and try again.; retry after GET succeeds; a pre-restart revision is stale unless content is identical.", actionTimeout},
	{"C-9", "E1 E2 E3 E4 J1", "piece", "owner", "PUT /v1/config/settings; teamup config reload; teamup config show", "idle_timeout_ms; event_batch_window_ms; on_demand; saved; running", "Route and hand changes show saved new/running old with (applies at next start); two pre-restart writes keep latest saved and old running; restart makes them equal; live keys never carry the label.", actionTimeout},
	{"C-10", "B1 C1 F1", "piece", "owner plus message sender", "PUT /v1/config/settings", "excerpt_bytes; max_message_bytes", "The next admitted send uses max_message_bytes and the next render uses excerpt_bytes without restart; one config.changed is delivered and no model starts.", actionTimeout},
	{"C-11", "F1 G1 G2 G3 G4", "piece", "owner plus scripted idle connector", "GET|PUT /v1/room/instructions; GET|PUT /v1/channels/{id}/instructions; teamup config reload", "expected_revision; text; instructions/room.md; instructions/channels/<channel-id>.md", "Hand edit bumps the ordered revision once and reaches the next tool result without a model start; stale write refuses; current write is byte-identical for multiline Unicode and trailing newline; empty deletes; channel deletion removes its file.", actionTimeout},
	{"C-12", "A1 I3", "piece", "owner", "teamup server up; retired GET /v1/project/settings, GET /v1/project/limits, GET|PUT /v1/project/agents-after-server-restart, GET|PATCH /v1/room/settings", "nine retired setting keys", "Each retired key produces its retired-key message and stops start; each replaced route returns 404.", actionTimeout},
	{"C-13", "F1 H1 H2 H3", "piece", "owner plus scripted manager", "teamup config reload; Create", "templates.json model; config.changed templates section", "A valid template reload changes the next worker's reported model and not an existing worker, including across reload/restart, without a model turn; invalid template refuses and the next Create still uses old template.", actionTimeout},
	{"C-14", "contract-only", "piece", "owner", "PUT /v1/config/settings; PATCH /v1/members/{id}", "display_name; avatar_seed; expected_revision", "Room routes return display_name, member routes return avatar_seed, validation is visible, and Web UI project.json and avatars.json are absent.", actionTimeout},
	{"C-15", "I1 I2 I3 J1", "piece", "owner with room stopped", "teamup config show|set|reload|path", "key; saved; running; default; start-only; meaning", "Every file key and command key correspond or explain absence; unknown key errors clearly; stopped set writes atomically under the lifecycle lock; stopped reload prints The room isn't running. Changes apply when it starts.", actionTimeout},
	{"C-16", "K1", "release", "owner using existing members", "P8 install, restart, teamup config show and member reads", "all settings, instructions, templates, display_name, avatar_seed", "Every pre-existing value and member survives migration, install and restart and the room starts; no compatibility or downgrade route is used.", actionTimeout},
	{"LOAD-1", "B5 D5 C4 J2 F2 F3", "release", "owner plus online/offline scripted consumers", "concurrent reload/write; SIGKILL exact PID; reconnect", "revision; whole-file bytes; config.changed frames; model-start frames", "Each serialized end state equals one complete order; crash leaves wholly old or new bytes and restart states which; offline consumer gets current state on connect; rapid changes converge to latest; zero model turns.", actionTimeout},
}

func TestCatalogCoversFrozenCases(t *testing.T) {
	byID := make(map[string]caseSpec, len(p2Cases))
	covered := make(map[byte]bool)
	for _, c := range p2Cases {
		if c.ID == "" || c.Stage == "" || c.Actor == "" || c.Route == "" || c.Fields == "" || c.Oracle == "" || c.Timeout != actionTimeout {
			t.Fatalf("incomplete P2 case: %+v", c)
		}
		if _, exists := byID[c.ID]; exists {
			t.Fatalf("duplicate P2 case %s", c.ID)
		}
		byID[c.ID] = c
		for _, source := range strings.Fields(c.Sources) {
			if len(source) > 0 && source[0] >= 'A' && source[0] <= 'K' {
				covered[source[0]] = true
			}
		}
	}
	for number := 1; number <= 16; number++ {
		id := fmt.Sprintf("C-%d", number)
		if _, ok := byID[id]; !ok {
			t.Errorf("accepted contract case %s is missing", id)
		}
	}
	for source := byte('A'); source <= 'K'; source++ {
		if !covered[source] {
			t.Errorf("independent use-case group %c is unmapped", source)
		}
	}
}
