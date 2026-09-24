package webui

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestReadClientBootstrapIsStrictAndCanonical(t *testing.T) {
	root := t.TempDir()
	document := fmt.Sprintf(`{"protocol_version":1,"project_id":"prj_00000000000000000000000000","project_root":%q,"socket_path":%q,"plugin_id":"teamup.webui","config_path":null}`,
		root, fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), "prj_00000000000000000000000000"))
	bootstrap, err := ReadClientBootstrap(strings.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if bootstrap.ProjectRoot != root || bootstrap.PluginID != webUIPluginID {
		t.Fatalf("bootstrap = %#v", bootstrap)
	}

	for name, mutation := range map[string]string{
		"unknown field":  strings.TrimSuffix(document, "}") + `,"extra":true}`,
		"trailing value": document + `{}`,
		"wrong plugin":   strings.Replace(document, "teamup.webui", "other.webui", 1),
		"bad project ID": strings.Replace(document, "prj_00000000000000000000000000", "prj_x", 1),
		"wrong socket":   strings.Replace(document, "@teamup-v1-u", "@wrong-u", 1),
		"config path":    strings.Replace(document, `"config_path":null`, `"config_path":"/tmp/config"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadClientBootstrap(strings.NewReader(mutation)); err == nil {
				t.Fatal("accepted invalid bootstrap")
			}
		})
	}
}

func TestRandomTokenContains256Bits(t *testing.T) {
	token, err := randomToken(strings.NewReader(strings.Repeat("x", bootstrapSecretBytes)))
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 {
		t.Fatalf("token length = %d, want 43", len(token))
	}
}
