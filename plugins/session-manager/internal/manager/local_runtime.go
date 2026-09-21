package manager

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
)

// LocalCodexRuntime launches the pinned local harness without a shell. The
// request-local lifecycle endpoint is added in the same runtime so no project
// configuration is rewritten per worker.
type LocalCodexRuntime struct {
	managerExecutable string
	environment       []string
	closeGrace        time.Duration
}

func NewLocalCodexRuntime(managerExecutable string, environment []string) (*LocalCodexRuntime, error) {
	resolved, err := resolveExecutable(managerExecutable, "")
	if err != nil {
		return nil, errors.New("resolve session manager executable")
	}
	if environment == nil {
		environment = os.Environ()
	}
	return &LocalCodexRuntime{managerExecutable: resolved, environment: append([]string(nil), environment...), closeGrace: 2 * time.Second}, nil
}

func (runtime *LocalCodexRuntime) Prepare(profile config.Profile) (config.Profile, error) {
	var err error
	profile.CodexBinary, err = resolveExecutable(profile.CodexBinary, "codex")
	if err != nil {
		return config.Profile{}, errors.New("resolve Codex executable")
	}
	profile.TeamupBinary, err = resolveExecutable(profile.TeamupBinary, "teamup")
	if err != nil {
		return config.Profile{}, errors.New("resolve Teamup executable")
	}
	return profile, nil
}

func (runtime *LocalCodexRuntime) Launch(ctx context.Context, profile config.Profile) (CodexController, error) {
	if !filepath.IsAbs(profile.CodexBinary) || filepath.Clean(profile.CodexBinary) != profile.CodexBinary {
		return nil, errors.New("prepared Codex executable is required")
	}
	return codex.Launch(ctx, codex.LaunchOptions{
		Executable:  profile.CodexBinary,
		Args:        []string{"app-server"},
		Directory:   profile.Workspace,
		Environment: append([]string(nil), runtime.environment...),
		CloseGrace:  runtime.closeGrace,
	})
}

func (runtime *LocalCodexRuntime) ListenLifecycle(bindingID string) (ProxyLifecycle, func() error, error) {
	directory, err := os.MkdirTemp("", "tu-sm.")
	if err != nil {
		return nil, nil, errors.New("create private lifecycle directory")
	}
	cleanup := func() error { return os.Remove(directory) }
	if err = os.Chmod(directory, 0o700); err != nil {
		_ = cleanup()
		return nil, nil, errors.New("protect lifecycle directory")
	}
	listener, err := codexproxy.ListenLifecycle(directory, bindingID)
	if err != nil {
		_ = cleanup()
		return nil, nil, err
	}
	return listener, cleanup, nil
}

func (runtime *LocalCodexRuntime) ProxyConfig(profile config.Profile, bindingID, lifecycleSocket string) (map[string]any, error) {
	return CodexProxyConfig(runtime.managerExecutable, profile.TeamupBinary, profile.CodexBinary, profile.Workspace, bindingID, lifecycleSocket)
}

func resolveExecutable(value, fallback string) (string, error) {
	if value == "" {
		value = fallback
	}
	if value == "" {
		return "", errors.New("executable is required")
	}
	resolved, err := exec.LookPath(value)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.New("executable path is not an executable regular file")
	}
	return resolved, nil
}

var _ CodexRuntime = (*LocalCodexRuntime)(nil)
