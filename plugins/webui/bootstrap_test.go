package webui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestReadClientBootstrapIsStrictAndCanonical(t *testing.T) {
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	} else {
		root = resolved
	}
	const projectID = "prj_00000000000000000000000000"
	endpoint := coreEndpoint(projectID)
	configPath := filepath.Join(root, ".teamup", "data", "plugins", "teamup.webui")
	document := fmt.Sprintf(`{"protocol_version":2,"project_id":"prj_00000000000000000000000000","project_root":%q,"socket_path":%q,"plugin_id":"teamup.webui","config_path":%q,"data_path":%q}`,
		root, endpoint, configPath, configPath)
	bootstrap, err := ReadClientBootstrap(strings.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if bootstrap.ProjectRoot != root || bootstrap.PluginID != webUIPluginID || bootstrap.ConfigPath == nil || *bootstrap.ConfigPath != configPath {
		t.Fatalf("bootstrap = %#v", bootstrap)
	}

	for name, mutation := range map[string]string{
		"old protocol":        strings.Replace(document, `"protocol_version":2`, `"protocol_version":1`, 1),
		"unknown field":       strings.TrimSuffix(document, "}") + `,"extra":true}`,
		"trailing value":      document + `{}`,
		"wrong plugin":        strings.Replace(document, "teamup.webui", "other.webui", 1),
		"bad project ID":      strings.Replace(document, "prj_00000000000000000000000000", "prj_x", 1),
		"wrong socket":        strings.Replace(document, strconv.Quote(endpoint), strconv.Quote(endpoint+".wrong"), 1),
		"missing config path": strings.Replace(document, `"config_path":`+strconv.Quote(configPath), `"config_path":null`, 1),
		"wrong config path":   strings.Replace(document, strconv.Quote(configPath), `"/tmp/config"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadClientBootstrap(strings.NewReader(mutation)); err == nil {
				t.Fatal("accepted invalid bootstrap")
			}
		})
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, configPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadClientBootstrap(strings.NewReader(document)); err == nil {
		t.Fatal("accepted a symlinked client config directory")
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadClientBootstrap(strings.NewReader(document)); err == nil {
		t.Fatal("accepted a file as client config directory")
	}
}

func TestRandomTokenContains256Bits(t *testing.T) {
	token, err := randomToken(strings.NewReader(strings.Repeat("x", randomTokenBytes)))
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 {
		t.Fatalf("token length = %d, want 43", len(token))
	}
}
