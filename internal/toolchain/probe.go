package toolchain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

// ProbeCore runs an explicitly selected executable's local version command.
func ProbeCore(path string) (buildinfo.Info, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "version", "--json").Output()
	if err != nil {
		return buildinfo.Info{}, fmt.Errorf("probe core executable: %w", err)
	}
	if len(output) > 4096 {
		return buildinfo.Info{}, errors.New("core version output is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.DisallowUnknownFields()
	var info buildinfo.Info
	if err := decoder.Decode(&info); err != nil {
		return buildinfo.Info{}, fmt.Errorf("decode core version: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return buildinfo.Info{}, errors.New("core version has trailing or invalid data")
	}
	if info.Name != buildinfo.Name || !safeIdentity(info.Version) || !safeIdentity(info.Commit) || !safeIdentity(info.BuildTime) {
		return buildinfo.Info{}, errors.New("core executable reports invalid build identity")
	}
	return info, nil
}
