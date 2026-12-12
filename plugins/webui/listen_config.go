package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

const webUIConfigRoute = "/v1/config/plugins/" + webUIPluginID

type listenSettings struct {
	Host      string         `json:"listen_host"`
	Port      webserver.Port `json:"port"`
	PublicURL string         `json:"public_url"`
}

type roomConfiguration struct {
	Revision string                     `json:"revision"`
	Plugins  map[string]json.RawMessage `json:"plugins"`
}

func (launcher *launcher) bindConfigured(ctx context.Context) (net.Listener, error) {
	if launcher.options.Listen != "" && launcher.options.PublicURL != "" {
		return launcher.bind()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Configuration uses a short-lived operator session without a browser
	// identity, so opening the page server doesn't attach a human connection.
	handle, err := launcher.core.bootstrapConnection(withWake(ctx), intentUse, browserConnection{})
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancelClose()
		_ = launcher.core.closeHandle(closeCtx, handle)
	}()
	config, err := launcher.core.readConfiguration(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("read Web UI settings: %w", err)
	}
	if section := config.Plugins[webUIPluginID]; len(section) != 0 {
		// An override bypasses decoding the corresponding saved fields.
		var saved listenSettings
		if launcher.options.Listen == "" {
			saved.Host = launcher.settings.Host
			if err := json.Unmarshal(section, &struct {
				Host *string         `json:"listen_host"`
				Port *webserver.Port `json:"port"`
			}{&saved.Host, &saved.Port}); err != nil {
				return nil, fmt.Errorf("read Web UI listener: %w", err)
			}
			launcher.settings.Host, launcher.settings.Port = saved.Host, saved.Port
		}
		if launcher.options.PublicURL == "" {
			if err := json.Unmarshal(section, &struct {
				PublicURL *string `json:"public_url"`
			}{&saved.PublicURL}); err != nil {
				return nil, fmt.Errorf("read Web UI public address: %w", err)
			}
			if saved.PublicURL != "" {
				parsed, err := parsePublicURL(saved.PublicURL)
				if err != nil {
					return nil, err
				}
				launcher.public = &parsed
				launcher.secureCookie = parsed.scheme == "https"
			}
		}
	}
	listener, err := launcher.bind()
	if err != nil {
		return nil, err
	}
	if launcher.options.Listen == "" && launcher.settings.Port == 0 {
		port := listener.Addr().(*net.TCPAddr).Port
		if err := launcher.core.saveListenPort(ctx, handle, config.Revision, port); err != nil {
			reason := strings.TrimRight(err.Error(), ".")
			fmt.Fprintf(launcherLog, "Couldn't save port %d in plugin.webui.json: %s. The next start picks a free port again.\n", port, reason)
		}
	}
	return listener, nil
}

func (client *coreClient) readConfiguration(ctx context.Context, handle roomHandle) (roomConfiguration, error) {
	var config roomConfiguration
	response, err := client.sessionRequest(ctx, handle, http.MethodGet, "/v1/config", nil, nil, intentPassive)
	if err != nil {
		return config, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return config, fmt.Errorf("core returned %s", response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes+1)).Decode(&config); err != nil {
		return config, err
	}
	if config.Revision == "" {
		return config, errors.New("core returned no settings revision")
	}
	return config, nil
}

func (client *coreClient) saveListenPort(ctx context.Context, handle roomHandle, revision string, port int) error {
	stale, err := client.putListenPort(ctx, handle, revision, port)
	if !stale {
		return err
	}
	config, err := client.readConfiguration(ctx, handle)
	if err != nil {
		return err
	}
	_, err = client.putListenPort(ctx, handle, config.Revision, port)
	return err
}

func (client *coreClient) putListenPort(ctx context.Context, handle roomHandle, revision string, port int) (stale bool, err error) {
	body, err := json.Marshal(struct {
		Revision string         `json:"expected_revision"`
		Values   map[string]int `json:"values"`
	}{revision, map[string]int{"port": port}})
	if err != nil {
		return false, err
	}
	headers := http.Header{"Content-Type": {"application/json"}}
	response, err := client.sessionRequest(ctx, handle, http.MethodPut, webUIConfigRoute, bytes.NewReader(body), headers, intentUse)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK {
		_, err := io.Copy(io.Discard, io.LimitReader(response.Body, maximumCoreResponseBytes))
		return false, err
	}
	var problem struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Problems []string `json:"problems"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, maximumCoreResponseBytes)).Decode(&problem)
	stale = response.StatusCode == http.StatusConflict && problem.Error.Code == "config_stale"
	switch {
	case len(problem.Problems) > 0:
		return stale, errors.New(strings.Join(problem.Problems, "; "))
	case problem.Error.Message != "":
		return stale, errors.New(problem.Error.Message)
	default:
		return stale, fmt.Errorf("core returned %s", response.Status)
	}
}
