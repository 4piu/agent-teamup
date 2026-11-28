package configprovider

import "testing"

// TestAT340U1Meanings (AT-340 U-1, SM-1): the three reworded setting
// descriptions read exactly as specified.
func TestAT340U1Meanings(t *testing.T) {
	want := map[string]string{
		"display_name":       "The room's name shown on the web page. Leave it empty to show none.",
		"low_delay_ms":       "The same wait for a low message. Never means it waits until something else wakes its recipient.",
		"land_message_count": "The most messages shown in one delivery; 0 shows only a count.",
	}
	for _, k := range buildKeys() {
		if w, ok := want[k.Name]; ok {
			if k.Meaning != w {
				t.Errorf("%s meaning = %q, want %q", k.Name, k.Meaning, w)
			}
			delete(want, k.Name)
		}
	}
	for name := range want {
		t.Errorf("key %s missing", name)
	}
}
