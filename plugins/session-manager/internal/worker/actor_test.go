package worker

import "testing"

// R-21 / D-R21: expectations are the complete frozen state × command table.
func TestCommandRefusalTable(t *testing.T) {
	commands := []string{"start", "stop", "clear", "compact", "change_model", "stop_task"}
	stopped := "The worker isn't running. Start it first."
	starting := "The worker is starting. Try again when it's running."
	recovering := "The worker is reconnecting. Try again when it's running."
	noTask := "The worker has no task running."
	for _, row := range []struct {
		state, subState, reason string
		want                    [6]string
	}{
		{"starting", "", "", [6]string{"The worker is already starting.", "", starting, starting, starting, noTask}},
		{"running", "idle", "", [6]string{"The worker is already running.", "", "", "", "", noTask}},
		{"running", "busy", "", [6]string{"The worker is already running.", "", "The worker is busy. Clear it when it's idle.", "The worker is busy. Compact when it's idle.", "The worker is busy. Change the model when it's idle.", ""}},
		{"recovering", "", "", [6]string{"The worker is reconnecting. Wait, or stop it first.", "", recovering, recovering, recovering, noTask}},
		{"stopped", "", "", [6]string{"", "The worker is already stopped.", stopped, stopped, stopped, noTask}},
		{"needs_you", "", "conversation_unavailable", [6]string{"", "", "", stopped, stopped, noTask}},
		{"needs_you", "", "auth_required", [6]string{"", "", stopped, stopped, stopped, noTask}},
		{"needs_you", "", "quota_exhausted", [6]string{"", "", stopped, stopped, stopped, noTask}},
		{"needs_you", "", "setup_required", [6]string{"", "", stopped, stopped, stopped, noTask}},
	} {
		for i, kind := range commands {
			t.Run(row.state+"/"+row.subState+"/"+row.reason+"/"+kind, func(t *testing.T) {
				got, err := commandRefusal(row.state, row.subState, row.reason, kind)
				if err != nil || got != row.want[i] {
					t.Fatalf("refusal=%q error=%v; want %q", got, err, row.want[i])
				}
			})
		}
		// R-31: Remove is allowed even when native work is unavailable.
		if got, err := commandRefusal(row.state, row.subState, row.reason, "remove"); got != "" || err != nil {
			t.Fatalf("remove from %s: %q %v", row.state, got, err)
		}
	}
}

func TestCommandRefusalRejectsInvalidInternalInputs(t *testing.T) {
	for _, row := range [][4]string{
		{"unknown", "", "", "start"},
		{"running", "unknown", "", "stop"},
		{"needs_you", "", "recoverable", "start"},
		{"running", "idle", "", "pause"},
		{"running", "idle", "", "resume"},
		{"running", "idle", "", "create"},
		{"running", "idle", "", "unknown"},
	} {
		if _, err := commandRefusal(row[0], row[1], row[2], row[3]); err == nil {
			t.Fatalf("invalid actor input accepted: %v", row)
		}
	}
	if got, err := commandRefusal("removed", "", "", "start"); err != nil || got != "The worker was removed." {
		t.Fatalf("removed: %q %v", got, err)
	}
}

// H3/H8: state refusals must win over capability refusals.
func TestClaudeCapabilityRefusalsAfterStateAdmission(t *testing.T) {
	for _, row := range []struct{ state, subState, kind, want string }{
		{"stopped", "", "compact", "The worker isn't running. Start it first."},
		{"running", "busy", "compact", "The worker is busy. Compact when it's idle."},
		{"running", "idle", "compact", "Claude Code can't compact a conversation from Teamup."},
		{"running", "idle", "stop_task", "The worker has no task running."},
		{"running", "busy", "stop_task", "Claude Code can't stop a running task from Teamup."},
	} {
		got, err := admitCommand(row.state, row.subState, "", row.kind, claudeCapabilityRefusal)
		if err != nil {
			t.Fatal(err)
		}
		if got != row.want {
			t.Fatalf("%+v: got %q", row, got)
		}
	}
}

func TestAdmissionDoesNotConsultAdapterForStateRefusal(t *testing.T) {
	for _, kind := range []string{"start", "stop", "clear", "compact", "change_model", "stop_task", "remove"} {
		got, err := admitCommand("removed", "", "", kind, func(string) string {
			t.Fatal("removed worker reached adapter")
			return ""
		})
		if err != nil || got != "The worker was removed." {
			t.Fatalf("%s: refusal=%q err=%v", kind, got, err)
		}
	}
	if _, err := admitCommand("invalid", "", "", "stop", func(string) string {
		t.Fatal("invalid state reached adapter")
		return ""
	}); err == nil {
		t.Fatal("invalid state accepted")
	}
}
