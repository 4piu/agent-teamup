package archtest

import "testing"

// Separate regressions preserve TestWorkerStructuralGuardMutations verbatim.
func TestWorkerArchitectureGuardRegressions(t *testing.T) {
	for _, verb := range []string{"INSERT", "UPDATE"} {
		for _, conflict := range []string{"ROLLBACK", "ABORT", "FAIL", "IGNORE", "REPLACE"} {
			t.Run(verb+" OR "+conflict, func(t *testing.T) {
				query := verb + " OR " + conflict + " INTO worker_commands SELECT * FROM worker_commands"
				if verb == "UPDATE" {
					query = verb + " OR " + conflict + " worker_commands SET state='done'"
				}
				source := "package chat; const query = `" + query + "`"
				assertWorkerStructureGuard(t, "../chat/other.go", source, true)
				assertWorkerStructureGuard(t, "../chat/worker_commands.go", source, false)
			})
		}
	}
	for _, tc := range []struct {
		name, source string
		bad          bool
	}{
		{"boolean helper", `package chat
func allowed(m Member) bool { return m.Worker != nil && m.Worker.State == "running" }
func control(m Member) bool { if allowed(m) { return true }; return false }`, true},
		{"comparison helper", `package chat; func allowed(m Member) bool { return m.Worker.State == "running" }`, true},
		{"aliased boolean helper", `package chat; func allowed(m Member) bool { w := m.Worker; allowed := w.State == "running"; return allowed }`, true},
		{"negated alias helper", `package chat; func allowed(m Member) bool { w := m.Worker; allowed := w.State == "running"; return !allowed }`, true},
		{"display return", `package chat; func display(m Member) string { return m.Worker.State }`, false},
		{"aliased display return", `package chat; func display(m Member) string { w := m.Worker; s := w.State; return s }`, false},
		{"formatted display", `package chat; func display(m Member) string { return fmt.Sprintf("running: %t", m.Worker.State == "running") }`, false},
		{"command helper", `package chat; func allowed(c WorkerCommand) bool { return c.State == "pending" }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertWorkerStructureGuard(t, "../chat/other.go", tc.source, tc.bad)
			assertWorkerStructureGuard(t, "../chat/reply_deadlines.go", tc.source, false)
		})
	}
}

func assertWorkerStructureGuard(t *testing.T, path, source string, wantBad bool) {
	t.Helper()
	bad, err := workerStructureViolations(path, source)
	if err != nil {
		t.Fatal(err)
	}
	if (len(bad) > 0) != wantBad {
		t.Errorf("%s: violations = %v; want bad=%v", path, bad, wantBad)
	}
}
