//go:build linux

package runtime

import (
	"os"
	"runtime"
	"testing"
)

func TestConfigureProfilingAtStartup(t *testing.T) {
	for _, test := range []struct {
		name     string
		value    string
		enabled  bool
		fraction int
	}{
		{name: "unset"},
		{name: "zero", value: "0"},
		{name: "one", value: "1", enabled: true, fraction: 5},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("TEAMUP_PROFILING", test.value)
			if test.name == "unset" {
				if err := os.Unsetenv("TEAMUP_PROFILING"); err != nil {
					t.Fatal(err)
				}
			}
			previous := runtime.SetMutexProfileFraction(0)
			t.Cleanup(func() { runtime.SetMutexProfileFraction(previous) })

			// The runtime exposes a fraction getter but no block-rate getter.
			var rates []int
			enabled := configureProfiling(func(rate int) { rates = append(rates, rate) })
			if enabled != test.enabled {
				t.Errorf("profiling enabled = %t, want %t", enabled, test.enabled)
			}
			if got := runtime.SetMutexProfileFraction(-1); got != test.fraction {
				t.Errorf("mutex sampling fraction = %d, want %d", got, test.fraction)
			}
			if test.enabled {
				if len(rates) != 1 || rates[0] != 10_000 {
					t.Errorf("block sampling rates = %v, want [10000]", rates)
				}
			} else if len(rates) != 0 {
				t.Errorf("block sampling changed to %v with profiling off", rates)
			}
		})
	}
}
