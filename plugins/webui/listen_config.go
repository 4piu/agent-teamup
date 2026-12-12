package webui

import (
	"encoding/json"
	"fmt"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

type listenSettings struct {
	Host      string         `json:"listen_host"`
	Port      webserver.Port `json:"port"`
	PublicURL string         `json:"public_url"`
}

func (launcher *launcher) applySavedListenSettings(section json.RawMessage) error {
	if len(section) == 0 {
		return nil
	}
	// An override bypasses decoding the corresponding saved fields.
	var saved listenSettings
	if launcher.options.Listen == "" {
		saved.Host = launcher.settings.Host
		if err := json.Unmarshal(section, &struct {
			Host *string         `json:"listen_host"`
			Port *webserver.Port `json:"port"`
		}{&saved.Host, &saved.Port}); err != nil {
			return fmt.Errorf("read Web UI listener: %w", err)
		}
		launcher.settings.Host, launcher.settings.Port = saved.Host, saved.Port
	}
	if launcher.options.PublicURL == "" {
		if err := json.Unmarshal(section, &struct {
			PublicURL *string `json:"public_url"`
		}{&saved.PublicURL}); err != nil {
			return fmt.Errorf("read Web UI public address: %w", err)
		}
		if saved.PublicURL != "" {
			parsed, err := parsePublicURL(saved.PublicURL)
			if err != nil {
				return err
			}
			launcher.public = &parsed
			launcher.secureCookie = parsed.scheme == "https"
		}
	}
	return nil
}
