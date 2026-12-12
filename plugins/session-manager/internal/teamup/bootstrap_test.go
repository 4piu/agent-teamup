package teamup

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

const bootstrapProject = "prj_0123456789abcdefghjkmnpqr8"

func bootstrapJSON(t *testing.T) string {
	t.Helper()
	endpoint, err := localruntime.Endpoint(bootstrapProject, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{
  "protocol_version":2,
  "project_id":%q,
  "socket_path":%q,
  "plugin_id":"teamup.session-manager",
  "service_id":"svc_0123456789abcdefghjkmnpqrs",
  "config_path":%q,
  "data_path":%q,
  "session_handle":"opaque-secret",
  "expires_at":"2030-01-02T03:04:05Z",
  "heartbeat_interval_ms":1000,
  "max_message_bytes":16384
}`, bootstrapProject, endpoint, filepath.Join(t.TempDir(), "manager.json"), t.TempDir())
}

func TestDecodeBootstrap(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(bootstrapJSON(t)))
	if err != nil {
		t.Fatal(err)
	}
	if document.PluginID != "teamup.session-manager" || document.HeartbeatIntervalMS != 1000 {
		t.Fatalf("bootstrap = %#v", document)
	}
}

func TestDecodeBootstrapRejectsUnknownFields(t *testing.T) {
	validBootstrap := bootstrapJSON(t)
	for name, document := range map[string]string{
		"unknown":    strings.Replace(validBootstrap, `"heartbeat_interval_ms":1000`, `"heartbeat_interval_ms":1000,"extra":true`, 1),
		"permission": strings.Replace(validBootstrap, `"heartbeat_interval_ms":1000`, `"heartbeat_interval_ms":1000,"permissions":[]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeBootstrap(strings.NewReader(document)); err == nil {
				t.Fatal("DecodeBootstrap accepted invalid document")
			}
		})
	}
}

// The message limit is the project setting: 1024 bytes to 1 MiB.
func TestDecodeBootstrapChecksTheMessageLimitRange(t *testing.T) {
	validBootstrap := bootstrapJSON(t)
	with := func(value string) string {
		return strings.Replace(validBootstrap, `"max_message_bytes":16384`, value, 1)
	}
	for name, document := range map[string]string{
		"missing": with(`"unused":0`), "zero": with(`"max_message_bytes":0`),
		"below the floor": with(`"max_message_bytes":1023`), "above the ceiling": with(`"max_message_bytes":1048577`),
	} {
		if _, err := DecodeBootstrap(strings.NewReader(document)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for _, value := range []string{"1024", "1048576"} {
		if _, err := DecodeBootstrap(strings.NewReader(with(`"max_message_bytes":` + value))); err != nil {
			t.Errorf("%s: %v", value, err)
		}
	}
}

func TestReadBootstrapConsumesDescriptorVariable(t *testing.T) {
	validBootstrap := bootstrapJSON(t)
	for name, document := range map[string]string{
		"valid":   validBootstrap,
		"invalid": `{"protocol_version":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if _, err = writer.WriteString(document); err != nil {
				t.Fatal(err)
			}
			_ = writer.Close()
			// ReadBootstrap closes the descriptor it reads, so give it a
			// duplicate rather than one the reader's finalizer also owns.
			fd, err := duplicateBootstrapPipe(reader)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(BootstrapFDEnv, fd)
			_, err = ReadBootstrap()
			if (err == nil) != (name == "valid") {
				t.Fatalf("ReadBootstrap error = %v", err)
			}
			if value, present := os.LookupEnv(BootstrapFDEnv); present {
				t.Fatalf("%s remains set to %q", BootstrapFDEnv, value)
			}
		})
	}
	t.Run("malformed", func(t *testing.T) {
		t.Setenv(BootstrapFDEnv, "not-a-descriptor")
		if _, err := ReadBootstrap(); err == nil {
			t.Fatal("ReadBootstrap accepted a malformed descriptor number")
		}
		if value, present := os.LookupEnv(BootstrapFDEnv); present {
			t.Fatalf("%s remains set to %q", BootstrapFDEnv, value)
		}
	})
}

func TestBootstrapCarriesTheRoomConfigWithinItsBound(t *testing.T) {
	validBootstrap := bootstrapJSON(t)
	withConfig := strings.Replace(validBootstrap, `"session_handle"`, `"config":{"revision":"aaaaaaaaaaaa","sections":{"plugin":{"codex_binary":"/opt/codex"}}},"session_handle"`, 1)
	document, err := DecodeBootstrap(strings.NewReader(withConfig))
	if err != nil || document.Config == nil || document.Config.Revision != "aaaaaaaaaaaa" || string(document.Config.Sections["plugin"]) != `{"codex_binary":"/opt/codex"}` {
		t.Fatalf("%+v %v", document, err)
	}
	if plain, err := DecodeBootstrap(strings.NewReader(validBootstrap)); err != nil || plain.Config != nil {
		t.Fatalf("a bootstrap without config: %+v %v", plain, err)
	}
	big := strings.Replace(validBootstrap, `"session_handle"`, `"x":"`+strings.Repeat("a", MaximumBootstrapSize)+`","session_handle"`, 1)
	if _, err := DecodeBootstrap(strings.NewReader(big)); err == nil {
		t.Fatal("an oversized bootstrap was accepted")
	}
}

func largeConfigSections() (templates, ownSettings string) {
	entries := make([]string, 32)
	for i := range entries {
		entries[i] = fmt.Sprintf(`"choice-%d":{"adapter":"codex-app-server","base_instructions":"%s"}`, i, strings.Repeat(`\u003c`, 16_000))
	}
	templates = "{" + strings.Join(entries, ",") + "}"
	ownSettings = `{"text":"` + strings.Repeat(`\u003c`, 256<<10-11) + `"}`
	return templates, ownSettings
}

func TestDecodeBootstrapCarriesCombinedTemplatesWithEscapedText(t *testing.T) {
	templates, ownSettings := largeConfigSections()
	sections := `"sections":{"templates":` + templates + `,"plugin":` + ownSettings + `}`
	bootstrap := strings.Replace(bootstrapJSON(t), `"session_handle"`, `"config":{"revision":"aaaaaaaaaaaa",`+sections+`},"session_handle"`, 1)
	document, err := DecodeBootstrap(strings.NewReader(bootstrap))
	if err != nil || document.Config == nil || string(document.Config.Sections["templates"]) != templates ||
		string(document.Config.Sections["plugin"]) != ownSettings {
		t.Fatalf("could not read %d bytes of applied templates: %v", len(templates), err)
	}
}

func TestDecodeBootstrapRejectsAnotherProjectsSocket(t *testing.T) {
	const otherProject = "prj_1123456789abcdefghjkmnpqr8"
	bootstrap := strings.Replace(bootstrapJSON(t), `"project_id":"`+bootstrapProject+`"`, `"project_id":"`+otherProject+`"`, 1)
	_, err := DecodeBootstrap(strings.NewReader(bootstrap))
	if err == nil || !strings.HasPrefix(err.Error(), "bootstrap socket_path") {
		t.Fatalf("mismatched project endpoint: %v", err)
	}
	if runtime.GOOS == "linux" && err.Error() != "bootstrap socket_path is not the bound project abstract address" {
		t.Fatalf("Linux refusal changed: %v", err)
	}
}
