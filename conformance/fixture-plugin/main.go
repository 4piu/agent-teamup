// Command fixture-plugin is the independently built R6 conformance service.
// It intentionally imports only the Go standard library.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

const maxBootstrapBytes = 64 << 10

type bootstrapDocument struct {
	ProtocolVersion int      `json:"protocol_version"`
	ProjectID       string   `json:"project_id"`
	SocketPath      string   `json:"socket_path"`
	PluginID        string   `json:"plugin_id"`
	ServiceID       string   `json:"service_id"`
	Permissions     []string `json:"permissions"`
	SessionHandle   string   `json:"session_handle"`
}

func main() {
	if marker := os.Getenv("TEAMUP_FIXTURE_STARTED_FILE"); marker != "" {
		if err := os.WriteFile(marker, []byte("started\n"), 0o600); err != nil {
			fatal(err)
		}
	}
	fdText := os.Getenv("TEAMUP_BOOTSTRAP_FD")
	fd, err := strconv.Atoi(fdText)
	if err != nil || fd < 3 {
		fatal(errors.New("TEAMUP_BOOTSTRAP_FD is missing or invalid"))
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		fatal(errors.New("bootstrap descriptor is unavailable"))
	}
	defer file.Close()
	limited := io.LimitReader(file, maxBootstrapBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		fatal(fmt.Errorf("read bootstrap: %w", err))
	}
	if len(data) == 0 || len(data) > maxBootstrapBytes {
		fatal(errors.New("bootstrap document is missing or too large"))
	}
	var document bootstrapDocument
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		fatal(fmt.Errorf("decode bootstrap: %w", err))
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		fatal(errors.New("bootstrap document contains trailing JSON"))
	}
	if document.ProtocolVersion != 1 || document.ProjectID == "" || document.SocketPath == "" ||
		document.PluginID == "" || document.ServiceID == "" || document.SessionHandle == "" {
		fatal(errors.New("bootstrap document is incomplete"))
	}
}

func fatal(err error) {
	_, _ = fmt.Fprintln(os.Stderr, "fixture-plugin:", err)
	os.Exit(1)
}
