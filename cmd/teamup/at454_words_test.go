package main

import "testing"

// AT-454: a plugin's persistent on/off reads Enable and Disable in the menu.
func TestAT454PluginMenuActionsSayEnableAndDisable(t *testing.T) {
	if got := pluginToggle(tuiAction{Label: "test.plugin", Enabled: true}); got.Label != "Disable test.plugin" || got.ID != "plugin-disable" {
		t.Fatalf("enabled plugin action = %+v", got)
	}
	if got := pluginToggle(tuiAction{Label: "test.plugin"}); got.Label != "Enable test.plugin" || got.ID != "plugin-enable" {
		t.Fatalf("disabled plugin action = %+v", got)
	}
	if got := pluginToggle(tuiAction{Label: "teamup.session-manager", Enabled: true}); got.Label != "Disable teamup.session-manager" || !got.Destructive {
		t.Fatalf("agent manager action = %+v", got)
	}
}
