//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/plugins"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestProjectSettingsDefaultsRoundTripAndOnDemandPreservation(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	config, err := readConfig(path)
	if err != nil || config.Settings == nil || *config.Settings != settings.Defaults() {
		t.Fatalf("defaults=%+v err=%v", config.Settings, err)
	}
	// Every field differs from its default, so a lost decoder/writer case is
	// observable rather than hidden by defaulting on the next read.
	chosen := settings.Settings{
		WatchInlineObservationMS: 6000, WatchDecisionDeadlineMS: 40000,
		JobsRunningPerOwner: 50, JobsRunningPerRoom: 500, NoticeBudgetPerOwner: 100,
		JobRetentionHours: 800, RecoveryBackoffMinMS: 6000, RecoveryBackoffMaxMS: 400000,
		WakeRetryMinMS: 70000, WakeRetryMaxMS: 800000,
		OperationQueueCapacity: 9,
		IdleTimeoutMS:          900000, DormantProbeIntervalMS: 3000,
		MaxMessageBytes: 20000, MaxToolResultBytes: 70000, WakeInboxBytes: 9000, ExcerptBytes: 600,
		MaxAttachmentBytes: 1 << 20, MaxMessageAttachments: 9,
		NormalDelayMS: 90000, LowDelayMS: -1, AmendMS: 5000, MaxAmendments: 7,
		ServiceChangeRatePerS: 200, ServiceChangeBurst: 700, EventBatchWindowMS: 200,
		ReplyGraceMS: 45000,
	}
	config.Settings = &chosen
	config.explicitSettings = nil // This programmatic write explicitly selects the full set.
	if err := writeConfig(path, config); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		if _, err := SetOnDemand(context.Background(), selected.Root, on); err != nil {
			t.Fatal(err)
		}
		got, err := readConfig(path)
		if err != nil || got.OnDemand != on || *got.Settings != chosen {
			t.Fatalf("round trip=%+v err=%v", got, err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := readConfig(path)
	if err != nil || *old.Settings != settings.Defaults() || old.OnDemand {
		t.Fatalf("old config=%+v err=%v", old, err)
	}
	// Programmatic callers predating settings may omit the optional pointer.
	if err := writeConfig(path, projectConfig{FormatVersion: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := readConfig(path)
	if err != nil || *got.Settings != settings.Defaults() {
		t.Fatalf("omitted settings=%+v err=%v", got, err)
	}
}

func TestReplyGraceSettingFieldIsWritable(t *testing.T) {
	var value settings.Settings
	field := settingField(&value, "reply_grace_ms")
	if field == nil {
		t.Fatal("reply_grace_ms is not a runtime config field")
	}
	*field = 1234
	if value.ReplyGraceMS != 1234 {
		t.Fatalf("reply_grace_ms=%d", value.ReplyGraceMS)
	}
}

func TestOnDemandRewriteKeepsOnlyExplicitKnobs(t *testing.T) {
	for _, tc := range []struct {
		name, knob string
		want       int64
	}{
		{"absent", "", 5000},
		{"explicit_default", `,"watch_inline_observation_ms":5000`, 5000},
		{"explicit_nondefault", `,"watch_inline_observation_ms":6000`, 6000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := Init(context.Background(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(selected.Root, ".teamup", "config.json")
			if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true}`), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.knob != "" {
				if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true`+tc.knob+`}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, enabled := range []bool{false, true} {
				if _, err := SetOnDemand(context.Background(), selected.Root, enabled); err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(data, &fields); err != nil {
					t.Fatal(err)
				}
				knobs := 0
				for name := range fields {
					if settingField(&settings.Settings{}, name) != nil {
						knobs++
					}
				}
				wantKnobs := 0
				if tc.knob != "" {
					wantKnobs = 1
				}
				if knobs != wantKnobs {
					t.Fatalf("rewrite froze defaults or lost explicit knob: %s", data)
				}
				if wantKnobs == 1 && fields["watch_inline_observation_ms"] == nil {
					t.Fatalf("explicit knob lost: %s", data)
				}
				config, err := readConfig(path)
				want := settings.Defaults()
				want.WatchInlineObservationMS = tc.want
				if err != nil || config.Settings == nil || *config.Settings != want {
					t.Fatalf("resolved settings=%+v err=%v", config.Settings, err)
				}
			}
		})
	}
}

func TestProjectSettingsStrictDecodeAndWriteValidation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	encoded, err := json.Marshal(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]int64
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	checkRejected := func(t *testing.T, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfig(path); err == nil {
			t.Fatalf("invalid config accepted: %s", contents)
		}
		actual, err := os.ReadFile(path)
		if err != nil || string(actual) != contents {
			t.Fatalf("invalid config rewritten: %v", err)
		}
	}
	for name, defaultValue := range fields {
		t.Run(name, func(t *testing.T) {
			for _, value := range []string{"null", "0", "-1", "true", `"1"`, "1.5", "1e4", "9223372036854775808"} {
				if (name == "normal_delay_ms" || name == "amend_ms" || name == "max_amendments" || name == "low_delay_ms" || name == "event_batch_window_ms" || name == "wake_inbox_bytes" || name == "reply_grace_ms") && value == "0" {
					continue // 0 is a valid delay, amendment or cap.
				}
				if name == "low_delay_ms" && value == "-1" {
					continue // -1 means a low entry never wakes on its own.
				}
				checkRejected(t, `{"format_version":1,"on_demand":true,"`+name+`":`+value+`}`)
			}
			v, _ := json.Marshal(defaultValue)
			checkRejected(t, `{"format_version":1,"on_demand":true,"`+name+`":`+string(v)+`,"`+name+`":`+string(v)+`}`)
		})
	}
	for _, fragment := range []string{
		`"watch_inline_observation_ms":35000`,
		`"jobs_running_per_owner":1001`,
		`"recovery_backoff_min_ms":300001`,
		`"member_epoch":1`,
	} {
		checkRejected(t, `{"format_version":1,"on_demand":true,`+fragment+`}`)
	}
	explicit := settings.Defaults()
	explicit.OperationQueueCapacity = 0
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = writeConfig(path, projectConfig{FormatVersion: 1, Settings: &explicit})
	if err == nil || !strings.Contains(err.Error(), "operation_queue_capacity") {
		t.Fatalf("invalid settings written: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("failed write changed config: %v", err)
	}
}

func TestDurationSettersPreserveCompleteConfigAndValidate(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	if got, err := DormantProbeInterval(selected.Root); err != nil || got != 2*time.Second {
		t.Fatalf("default probe interval = %v, %v", got, err)
	}
	if _, err := SetIdleTimeout(context.Background(), selected.Root, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := SetDormantProbeInterval(context.Background(), selected.Root, 500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["idle_timeout_ms"] != float64(900000) || fields["dormant_probe_interval_ms"] != float64(500) {
		t.Fatalf("written config = %s", data)
	}
	if fields["jobs_running_per_owner"] != float64(settings.Defaults().JobsRunningPerOwner) {
		t.Fatalf("a duration setter lost an explicit default: %s", data)
	}
	if got, err := DormantProbeInterval(selected.Root); err != nil || got != 500*time.Millisecond {
		t.Fatalf("probe interval = %v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetDormantProbeInterval(context.Background(), selected.Root, 750*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fields = map[string]any{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["dormant_probe_interval_ms"] != float64(750) || len(fields) != 3 {
		t.Fatalf("a duration setter expanded a sparse config: %s", data)
	}
	for _, bad := range []time.Duration{time.Second, 25 * time.Hour} {
		if _, err := SetIdleTimeout(context.Background(), selected.Root, bad); err == nil {
			t.Fatalf("idle timeout %s accepted", bad)
		}
	}
	if _, err := SetDormantProbeInterval(context.Background(), selected.Root, 1500*time.Microsecond); err == nil {
		t.Fatal("a sub-millisecond probe interval was accepted")
	}
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true,"dormant_probe_interval_ms":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := DormantProbeInterval(selected.Root); err != nil || got != time.Duration(settings.Defaults().DormantProbeIntervalMS)*time.Millisecond {
		t.Fatalf("invalid dormant interval did not use compiled default: %s, %v", got, err)
	}
}

// agents_after_server_restart defaults to an explicitly written last_state,
// round-trips every value, preserves the complete config, and refuses anything
// else visibly; the server's reader sees the file at each call.
func TestAgentsAfterServerRestartSetting(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	read := agentsAfterServerRestartReader(path)
	if got, err := AgentsAfterServerRestart(context.Background(), selected.Root); err != nil || got != plugins.AgentsLastState {
		t.Fatalf("default = %q, %v", got, err)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), `"agents_after_server_restart":"last_state"`) {
		t.Fatalf("the explicit default is missing: %s, %v", data, err)
	}
	for _, value := range []plugins.AgentsAfterServerRestart{plugins.AgentsOff, plugins.AgentsOn, plugins.AgentsLastState} {
		if got, err := SetAgentsAfterServerRestart(context.Background(), selected.Root, string(value)); err != nil || got != value {
			t.Fatalf("set %q = %q, %v", value, got, err)
		}
		if got, err := read(); err != nil || got != value {
			t.Fatalf("reader after set %q = %q, %v", value, got, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["agents_after_server_restart"] != "last_state" || fields["jobs_running_per_owner"] != float64(settings.Defaults().JobsRunningPerOwner) {
		t.Fatalf("written config = %s", data)
	}
	for _, bad := range []string{"", "On", "last-state", "always"} {
		if _, err := SetAgentsAfterServerRestart(context.Background(), selected.Root, bad); err == nil {
			t.Fatalf("value %q accepted", bad)
		}
	}
	for _, document := range []string{
		`{"format_version":1,"on_demand":true,"agents_after_server_restart":"sometimes"}`,
		`{"format_version":1,"on_demand":true,"agents_after_server_restart":null}`,
		`{"format_version":1,"on_demand":true,"agents_after_server_restart":1}`,
	} {
		if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := AgentsAfterServerRestart(context.Background(), selected.Root); err == nil {
			t.Fatalf("invalid configured value accepted: %s", document)
		}
		if _, err := read(); err == nil {
			t.Fatalf("the server's reader accepted %s", document)
		}
	}
}

func TestRemovedWakeKeysAreRefusedWithTheirReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for key, replacement := range map[string]string{
		"wake_reminder_interval_ms": "no periodic reminder",
		"wake_coalesce_ms":          "normal_delay_ms",
		"low_wake_after_ms":         "low_delay_ms",
	} {
		contents := `{"format_version":1,"on_demand":true,"` + key + `":60000}`
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := readConfig(path)
		if err == nil || !strings.Contains(err.Error(), strconv.Quote(key)) || !strings.Contains(err.Error(), "removed") || !strings.Contains(err.Error(), replacement) {
			t.Fatalf("%s: err = %v", key, err)
		}
		actual, readErr := os.ReadFile(path)
		if readErr != nil || string(actual) != contents {
			t.Fatalf("%s: refused config was rewritten: %v", key, readErr)
		}
	}
}

func TestNotificationBatchKeysRoundTripAndKeepDefaultsWhenAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true,"low_delay_ms":-1,"normal_delay_ms":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	want := settings.Defaults()
	want.LowDelayMS, want.NormalDelayMS = -1, 0
	if *config.Settings != want {
		t.Fatalf("settings = %+v, want %+v", *config.Settings, want)
	}
}

func TestWakeRetryBoundsAreReadFromTheProjectEachTime(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	minimum, maximum, err := WakeRetryBounds(selected.Root)
	if err != nil || minimum != time.Minute || maximum != 15*time.Minute {
		t.Fatalf("defaults = %v %v %v", minimum, maximum, err)
	}
	path := filepath.Join(selected.Root, ".teamup", "config.json")
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true,"wake_retry_min_ms":5000,"wake_retry_max_ms":120000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if minimum, maximum, err = WakeRetryBounds(selected.Root); err != nil || minimum != 5*time.Second || maximum != 2*time.Minute {
		t.Fatalf("changed = %v %v %v", minimum, maximum, err)
	}
	if err := os.WriteFile(path, []byte(`{"format_version":1,"on_demand":true,"wake_retry_min_ms":900000,"wake_retry_max_ms":60000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = WakeRetryBounds(selected.Root); err == nil {
		t.Fatal("min above max was accepted")
	}
}
