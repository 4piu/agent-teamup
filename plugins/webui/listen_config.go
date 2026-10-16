package webui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
)

type listenDocument struct {
	Port int `json:"port"`
}

// A listen document has exactly one integer port, including no duplicate keys.
func (document *listenDocument) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	invalid := errors.New("expected one port integer from 1 through 65535")
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return invalid
	}
	if token, err := decoder.Token(); err != nil || token != "port" {
		return invalid
	}
	var port int
	if err := decoder.Decode(&port); err != nil || port < 1 || port > 65535 {
		return invalid
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || requireJSONEOF(decoder) != nil {
		return invalid
	}
	document.Port = port
	return nil
}

// Decision: save the first bound default port and reuse it. Serves: browser
// preferences and return addresses keep the same origin across restarts.
// Evidence: binding :0 each time changes that origin. Alternative: require
// --listen on every run; cost: one editable config file, with visible errors
// rather than a replacement port. The existing server lock serializes starts;
// the config lock and atomic writer keep the saved document whole.
func (launcher *launcher) bindDefault() (net.Listener, error) {
	unlock, err := launcher.lockConfig()
	if err != nil {
		return nil, err
	}
	defer unlock()
	path := filepath.Join(*launcher.bootstrap.ConfigPath, "listen.json")
	var document listenDocument
	if err := readConfigDocument(path, "Web UI listen port", &document, func() bool { return document.Port >= 1 && document.Port <= 65535 }); err != nil {
		return nil, fmt.Errorf("read Web UI listen port %s: %w", path, err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(document.Port))
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", address, err)
	}
	bound, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !bound.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		_ = listener.Close()
		return nil, errors.New("listener did not bind exact IPv4 loopback")
	}
	if document.Port == 0 {
		if err := writeConfigDocument(path, listenDocument{Port: bound.Port}); err != nil {
			_ = listener.Close()
			return nil, fmt.Errorf("save Web UI listen port %s for %s: %w", path, listener.Addr(), err)
		}
	}
	return listener, nil
}
