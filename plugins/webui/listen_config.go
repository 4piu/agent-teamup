package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

const listenSettingsFolder = ".teamup/config"

type listenSettings struct {
	Host      string         `json:"listen_host"`
	Port      webserver.Port `json:"port"`
	PublicURL string         `json:"public_url"`
}

func (launcher *launcher) loadSavedListenSettings() error {
	folder := filepath.Join(launcher.bootstrap.ProjectRoot, listenSettingsFolder)
	data, err := configprovider.ReadPluginSettings(folder, webUIPluginID)
	if err != nil {
		return err
	}
	if data == nil {
		return errors.New("file is missing")
	}
	path := launcher.bootstrap.settingsSchemaPath
	if !canonicalAbsolutePath(path) {
		return errors.New("the Web UI bundle did not supply its settings schema path")
	}
	schema, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the installed settings schema: %w", err)
	}
	if err := configprovider.CheckPluginFileAgainst(schema, data); err != nil {
		return err
	}
	saved := launcher.settings
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	if launcher.options.Listen == "" {
		launcher.settings.Host, launcher.settings.Port = saved.Host, saved.Port
	}
	if launcher.options.PublicURL == "" && saved.PublicURL != "" {
		parsed, err := parsePublicURL(saved.PublicURL)
		if err != nil {
			return err
		}
		launcher.public = &parsed
		launcher.secureCookie = parsed.scheme == "https"
	}
	return nil
}

func (launcher *launcher) bindConfigured(ctx context.Context) (net.Listener, error) {
	if launcher.options.Listen != "" && launcher.options.PublicURL != "" {
		return launcher.bind()
	}
	if err := launcher.loadSavedListenSettings(); err != nil {
		file := listenSettingsFolder + "/" + configprovider.PluginFile(webUIPluginID)
		return nil, fmt.Errorf("Couldn't read the web page settings: %s: %w", file, err)
	}
	listener, err := launcher.bind()
	if err != nil {
		return nil, err
	}
	if launcher.options.Listen == "" && launcher.settings.Port == 0 {
		port := listener.Addr().(*net.TCPAddr).Port
		if err := launcher.core.saveListenPort(ctx, port); err != nil {
			reason := strings.TrimRight(err.Error(), ".")
			fmt.Fprintf(launcherLog, "Couldn't save port %d in plugin.webui.json: %s. The next start picks a free port again.\n", port, reason)
		}
	}
	return listener, nil
}
