package configprovider

import (
	"encoding/json"
	"strings"
	"testing"
)

const retiredSettings = `{"format_version":2,"land_message_bytes":9000}`

func retiredKeyListed(p *Provider) bool {
	for _, pr := range p.Current().Problems {
		if pr.File == settingsFile && pr.Key == "land_message_bytes" {
			return true
		}
	}
	return false
}

func openRetired(t *testing.T) (*Provider, string) {
	t.Helper()
	root := newRoot(t)
	put(t, root, settingsFile, retiredSettings)
	p := open(t, root)
	if !retiredKeyListed(p) {
		t.Fatalf("fixture: retired key not listed: %v", lines(p.Current().Problems))
	}
	return p, root
}

// A-1: a problem already in the folder doesn't refuse an unrelated write.
func TestConfigWriteOldProblemDoesNotRefuse(t *testing.T) {
	p, _ := openRetired(t)
	const chn = "instructions/channels/chn_1.md"
	if _, err := p.WriteInstruction(chn, "hello"); err != nil {
		t.Fatalf("write instruction: %v", err)
	}
	if !retiredKeyListed(p) {
		t.Fatal("retired key gone after instruction write")
	}
	if err := p.DeleteFile(chn); err != nil {
		t.Fatalf("delete instruction: %v", err)
	}
	if !retiredKeyListed(p) {
		t.Fatal("retired key gone after instruction removal")
	}
	_, problems, err := p.WriteSection("settings", p.Current().Revision, map[string]json.RawMessage{"normal_delay_ms": json.RawMessage("5000")})
	if err != nil || len(problems) > 0 {
		t.Fatalf("settings write: %v %v", err, lines(problems))
	}
	if !retiredKeyListed(p) {
		t.Fatal("retired key gone after settings write")
	}
}

// A-2: a refusal names only the problem the write adds.
func TestConfigWriteRefusalNamesOnlyNewProblem(t *testing.T) {
	p, _ := openRetired(t)
	_, problems, err := p.WriteSection("settings", p.Current().Revision, map[string]json.RawMessage{"normal_delay_ms": json.RawMessage("-5")})
	if err == nil || len(problems) != 1 || problems[0].Key != "normal_delay_ms" {
		t.Fatalf("want one normal_delay_ms problem, got err=%v problems=%v", err, lines(problems))
	}
	if !strings.HasPrefix(err.Error(), "Nothing written: settings.json: normal_delay_ms: ") || strings.Contains(err.Error(), "land_message_bytes") {
		t.Fatalf("error text: %q", err)
	}
}
