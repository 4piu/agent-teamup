package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeAcceptsPinnedAntigravitySurface(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestAntigravityProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_ANTIGRAVITY_PROBE_HELPER=1"), Timeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if observation.Version != PinnedVersion || len(observation.Flags) != len(requiredHelpFlags) {
		t.Fatalf("observation = %#v", observation)
	}
}

func TestProbeRejectsMissingAntigravitySurface(t *testing.T) {
	for _, mode := range []string{"missing-input"} {
		t.Run(mode, func(t *testing.T) {
			_, err := Probe(context.Background(), ProbeOptions{
				Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestAntigravityProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
				Environment: append(os.Environ(), "TEAMUP_ANTIGRAVITY_PROBE_HELPER=1", "TEAMUP_ANTIGRAVITY_PROBE_MODE="+mode), Timeout: 3 * time.Second,
			})
			if err == nil {
				t.Fatal("drifted Antigravity fixture was accepted")
			}
		})
	}
}

func TestProbeAllowsNewAntigravityVersion(t *testing.T) {
	observation, err := Probe(context.Background(), ProbeOptions{
		Executable: os.Args[0], ArgumentPrefix: []string{"-test.run=^TestAntigravityProbeHelper$", "--"}, Directory: filepath.Clean(t.TempDir()),
		Environment: append(os.Environ(), "TEAMUP_ANTIGRAVITY_PROBE_HELPER=1", "TEAMUP_ANTIGRAVITY_PROBE_MODE=wrong-version"), Timeout: 3 * time.Second,
	})
	if err != nil || observation.Version != "1.2.8" {
		t.Fatalf("observation=%+v err=%v", observation, err)
	}
}

func TestAntigravityProbeHelper(t *testing.T) {
	if os.Getenv("TEAMUP_ANTIGRAVITY_PROBE_HELPER") != "1" {
		return
	}
	mode := os.Getenv("TEAMUP_ANTIGRAVITY_PROBE_MODE")
	argument := os.Args[len(os.Args)-1]
	switch argument {
	case "--version":
		if mode == "wrong-version" {
			_, _ = os.Stdout.WriteString("1.2.8\n")
		} else {
			_, _ = os.Stdout.WriteString(PinnedVersion + "\n")
		}
	case "--help":
		for _, flag := range requiredHelpFlags {
			if mode != "missing-input" || flag != "--input-format" {
				_, _ = os.Stderr.WriteString(flag + "\n")
			}
		}
	default:
		os.Exit(9)
	}
	os.Exit(0)
}
