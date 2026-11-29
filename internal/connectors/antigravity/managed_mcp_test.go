package antigravity

import "testing"

func TestIdentityAndSessionForm(t *testing.T) {
	if AdapterID != "antigravity-acp" || SubjectNamespace != "antigravity" || ServerName != "teamup-antigravity" || AdapterVersion != "1" {
		t.Fatal("identity changed")
	}
	for value, want := range map[string]bool{
		"7feb2913-9f4c-49f3-a328-1a8f1dc67fbd": true,
		"7FEB2913-9F4C-49F3-A328-1A8F1DC67FBD": false,
		"ses_0123456789abcdefghijklmnop":       false,
		"7feb2913-9f4c-49f3-a328-1a8f1dc67fb":  false,
		"":                                     false,
	} {
		if ValidSession(value) != want {
			t.Errorf("ValidSession(%q) = %v", value, !want)
		}
	}
}
