package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
)

const discordBridgePluginID = "teamup.discord-bridge"

var discordID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

type discordSetupDocument struct {
	FormatVersion  int    `json:"format_version"`
	GuildID        string `json:"discord_guild_id"`
	ChannelID      string `json:"discord_channel_id"`
	OwnerID        string `json:"discord_owner_user_id"`
	TokenPath      string `json:"bot_token_path"`
	StateDirectory string `json:"state_directory"`
}

func firstPartyActiveDirectory(pluginID string) (string, error) {
	if err := plugins.ValidatePluginID(pluginID); err != nil {
		return "", err
	}
	selected, err := project.Discover(context.Background(), ".")
	if err != nil {
		return "", err
	}
	registry, err := currentProjectRegistry()
	if err != nil {
		return "", err
	}
	if _, err := registry.Get(context.Background(), pluginID); err != nil {
		return "", err
	}
	return filepath.Join(selected.Root, ".teamup", "plugin-config", pluginID, "active"), nil
}

func prepareFirstPartySetup(pluginID string, jsonOutput bool, stdin io.Reader, stdout, stderr io.Writer) int {
	if pluginID != discordBridgePluginID {
		return ExitOK
	}
	active, err := firstPartyActiveDirectory(pluginID)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the project is unavailable", "locate plugin settings", err)
	}
	path := filepath.Join(active, "config.json")
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return pluginRuntimeError(stderr, jsonOutput, "setup_required", "Discord bridge settings are not a private regular file; run teamup plugin configure explicitly", "check plugin settings", errors.New("invalid active configuration file"))
		}
		if err := validateDiscordSetup(path); err != nil {
			return pluginRuntimeError(stderr, jsonOutput, "setup_required", "Discord bridge settings are invalid; run teamup plugin configure explicitly", "check plugin settings", err)
		}
		return ExitOK
	} else if !errors.Is(err, os.ErrNotExist) {
		return pluginRuntimeError(stderr, jsonOutput, "setup_required", "Discord bridge settings could not be read", "check plugin settings", err)
	}
	if jsonOutput || !interactiveInput(stdin) {
		return pluginRuntimeError(stderr, jsonOutput, "setup_required", "Discord bridge setup requires a terminal; run teamup plugin configure teamup.discord-bridge before enabling", "configure plugin", errors.New("missing active/config.json"))
	}
	return runDiscordSetup(active, stdin, stdout, stderr)
}

func validateDiscordSetup(path string) error {
	active := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(active)
	if err != nil || resolved != active {
		return errors.New("Discord settings directory contains a symlink")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > 64<<10 {
		return errors.New("invalid configuration size")
	}
	var document discordSetupDocument
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing configuration data")
	}
	if document.FormatVersion != 1 || !discordID.MatchString(document.GuildID) || !discordID.MatchString(document.ChannelID) || !discordID.MatchString(document.OwnerID) {
		return errors.New("unsupported or invalid Discord settings")
	}
	if document.TokenPath != filepath.Join(active, "bot-token") || document.StateDirectory != filepath.Join(active, "state") {
		return errors.New("Discord settings refer outside the active directory")
	}
	if _, err := readDiscordTokenFile(document.TokenPath); err != nil {
		return err
	}
	info, err := os.Lstat(document.StateDirectory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("Discord state directory is missing or unsafe")
	}
	stateResolved, err := filepath.EvalSymlinks(document.StateDirectory)
	if err != nil || stateResolved != document.StateDirectory {
		return errors.New("Discord state directory contains a symlink")
	}
	stateStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stateStat.Uid != uint32(os.Geteuid()) {
		return errors.New("Discord state directory is not owned by the current user")
	}
	return nil
}

func runFirstPartyConfigure(pluginID string, jsonOutput bool, stdin io.Reader, stdout, stderr io.Writer) int {
	active, err := firstPartyActiveDirectory(pluginID)
	if err != nil {
		return pluginRuntimeError(stderr, jsonOutput, "project_unavailable", "the project is unavailable", "locate plugin settings", err)
	}
	if pluginID != discordBridgePluginID {
		if jsonOutput {
			return writePluginJSON(stdout, stderr, "plugin.configure", map[string]any{"plugin_id": pluginID, "changed": false, "setup_required": true, "active_directory": active})
		}
		_, _ = fmt.Fprintf(stdout, "No guided setup is available for %s. Follow the plugin's setup instructions and place its settings under %s.\n", pluginID, active)
		return ExitOK
	}
	if jsonOutput || !interactiveInput(stdin) {
		return pluginRuntimeError(stderr, jsonOutput, "setup_required", "Discord bridge guided setup requires a terminal", "configure plugin", errors.New("run teamup plugin configure teamup.discord-bridge in a terminal"))
	}
	return runDiscordSetup(active, stdin, stdout, stderr)
}

func runDiscordSetup(active string, stdin io.Reader, stdout, stderr io.Writer) int {
	reader := bufio.NewReader(stdin)
	var previous discordSetupDocument
	if data, err := os.ReadFile(filepath.Join(active, "config.json")); err == nil {
		_ = json.Unmarshal(data, &previous)
	}
	fields := []struct{ name, label, prior string }{
		{"discord_guild_id", "Discord guild ID", previous.GuildID},
		{"discord_channel_id", "Discord text-channel ID", previous.ChannelID},
		{"discord_owner_user_id", "Discord owner user ID", previous.OwnerID},
	}
	values := make([]string, len(fields))
	for index, field := range fields {
		for {
			value, err := promptSetupLine(reader, stdout, field.label, field.prior)
			if err != nil {
				return pluginRuntimeError(stderr, false, "setup_cancelled", "Discord bridge setup was cancelled", "read plugin settings", err)
			}
			if discordID.MatchString(value) {
				values[index] = value
				break
			}
			_, _ = fmt.Fprintf(stdout, "%s must be a non-zero decimal ID of at most 20 digits.\n", field.name)
		}
	}
	defaultToken := ""
	if info, err := os.Lstat(filepath.Join(active, "bot-token")); err == nil && info.Mode().IsRegular() {
		defaultToken = filepath.Join(active, "bot-token")
	}
	tokenSource, err := promptSetupLine(reader, stdout, "Existing private bot-token file (mode 0600)", defaultToken)
	if err != nil {
		return pluginRuntimeError(stderr, false, "setup_cancelled", "Discord bridge setup was cancelled", "read token file path", err)
	}
	token, err := readDiscordTokenFile(tokenSource)
	if err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bot-token file must be an owned regular file with mode 0600 and one non-empty token", "validate token file", err)
	}
	if err := ensurePrivateDirectory(active); err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bridge settings directory is unsafe", "prepare plugin settings", err)
	}
	state := filepath.Join(active, "state")
	if err := ensurePrivateDirectory(state); err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bridge state directory is unsafe", "prepare plugin state", err)
	}
	tokenPath := filepath.Join(active, "bot-token")
	if err := writePrivateFileAtomic(tokenPath, token); err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bridge token could not be saved", "save plugin token", err)
	}
	document := discordSetupDocument{FormatVersion: 1, GuildID: values[0], ChannelID: values[1], OwnerID: values[2], TokenPath: tokenPath, StateDirectory: state}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bridge settings could not be encoded", "save plugin settings", err)
	}
	if err := writePrivateFileAtomic(filepath.Join(active, "config.json"), append(encoded, '\n')); err != nil {
		return pluginRuntimeError(stderr, false, "setup_required", "Discord bridge settings could not be saved", "save plugin settings", err)
	}
	_, _ = fmt.Fprintf(stdout, "Discord bridge settings saved under %s. If the service is running, disable and re-enable it to apply changes.\n", active)
	return ExitOK
}

func promptSetupLine(reader *bufio.Reader, output io.Writer, label, prior string) (string, error) {
	if prior == "" {
		_, _ = fmt.Fprintf(output, "%s: ", label)
	} else {
		_, _ = fmt.Fprintf(output, "%s [%s]: ", label, prior)
	}
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	value := strings.TrimSpace(line)
	if value == "" {
		value = prior
	}
	if value == "" {
		return "", errors.New("required value was not provided")
	}
	return value, nil
}

func readDiscordTokenFile(path string) ([]byte, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if absolute != filepath.Clean(absolute) {
		return nil, errors.New("token path is not canonical")
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil || resolved != absolute {
		return nil, errors.New("token path is not canonical or contains a symlink")
	}
	fd, err := syscall.Open(absolute, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "private-discord-token")
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || os.FileMode(stat.Mode).Perm() != 0o600 || stat.Size < 1 || stat.Size > 4096 {
		return nil, errors.New("token file must be regular, private, and at most 4096 bytes")
	}
	if stat.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("token file must be owned by the current user")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return nil, err
	}
	if len(data) != int(stat.Size) {
		return nil, errors.New("token file changed while being read")
	}
	value := strings.TrimSpace(string(data))
	if value == "" || strings.ContainsAny(value, " \t\r\n\x00") {
		return nil, errors.New("invalid token format")
	}
	return []byte(value + "\n"), nil
}

func ensurePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		parent := filepath.Dir(path)
		if parent == path {
			return errors.New("invalid settings directory")
		}
		if _, parentErr := os.Lstat(parent); errors.Is(parentErr, os.ErrNotExist) {
			if err := ensurePrivateDirectory(parent); err != nil {
				return err
			}
		} else if parentErr != nil {
			return parentErr
		}
		resolved, resolveErr := filepath.EvalSymlinks(parent)
		if resolveErr != nil || resolved != parent {
			return errors.New("settings parent contains a symlink")
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("directory is not private")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("directory contains a symlink")
	}
	return nil
}

func writePrivateFileAtomic(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return errors.New("existing settings file is not a private regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".teamup-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
