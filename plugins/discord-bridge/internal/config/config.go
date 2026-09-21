// Package config owns the bridge's strict plugin-private configuration and
// filesystem checks. It never retains or persists the bot token.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"
)

const (
	FormatVersion      = 1
	MaximumConfigBytes = 64 << 10
	MaximumTokenBytes  = 4096
	StateDatabaseName  = "discord-bridge.sqlite3"
)

var discordIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

type Document struct {
	FormatVersion      int    `json:"format_version"`
	DiscordGuildID     string `json:"discord_guild_id"`
	DiscordChannelID   string `json:"discord_channel_id"`
	DiscordOwnerUserID string `json:"discord_owner_user_id"`
	BotTokenPath       string `json:"bot_token_path"`
	StateDirectory     string `json:"state_directory"`
}

func Load(path string) (Document, error) {
	data, err := readPrivateRegularFile(path, 0o600, MaximumConfigBytes)
	if err != nil {
		return Document{}, fmt.Errorf("read configuration: %w", err)
	}
	if err := rejectDuplicateNames(data); err != nil {
		return Document{}, fmt.Errorf("decode configuration: %w", err)
	}
	var document Document
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return Document{}, fmt.Errorf("decode configuration: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Document{}, errors.New("decode configuration: trailing JSON data")
	}
	if err := document.Validate(); err != nil {
		return Document{}, err
	}
	if err := validatePrivateDirectory(document.StateDirectory); err != nil {
		return Document{}, fmt.Errorf("state directory: %w", err)
	}
	tokenFile, _, err := inspectPrivateRegularFile(document.BotTokenPath, 0o600, MaximumTokenBytes)
	if err != nil {
		return Document{}, fmt.Errorf("bot token file: %w", err)
	}
	if err := tokenFile.Close(); err != nil {
		return Document{}, errors.New("bot token file: close failed")
	}
	return document, nil
}

func (document Document) Validate() error {
	if document.FormatVersion != FormatVersion {
		return fmt.Errorf("unsupported format_version %d", document.FormatVersion)
	}
	for name, value := range map[string]string{
		"discord_guild_id": document.DiscordGuildID, "discord_channel_id": document.DiscordChannelID,
		"discord_owner_user_id": document.DiscordOwnerUserID,
	} {
		if !discordIDPattern.MatchString(value) {
			return fmt.Errorf("%s must be a non-zero decimal Discord ID of at most 20 digits", name)
		}
	}
	for name, value := range map[string]string{"bot_token_path": document.BotTokenPath, "state_directory": document.StateDirectory} {
		if !canonicalAbsolutePath(value) {
			return fmt.Errorf("%s must be a canonical absolute path", name)
		}
	}
	return nil
}

// ReadBotToken re-checks the file at point of use and returns a trimmed token.
// Callers should keep it only in memory and avoid wrapping it in errors.
func ReadBotToken(path string) (string, error) {
	data, err := readPrivateRegularFile(path, 0o600, MaximumTokenBytes)
	if err != nil {
		return "", errors.New("read bot token from private file")
	}
	if !utf8.Valid(data) {
		return "", errors.New("bot token is not valid UTF-8")
	}
	token := strings.TrimSpace(string(data))
	if token == "" || strings.IndexByte(token, 0) >= 0 || strings.ContainsAny(token, "\r\n\t ") {
		return "", errors.New("bot token has an invalid format")
	}
	return token, nil
}

func (document Document) DatabasePath() string {
	return filepath.Join(document.StateDirectory, StateDatabaseName)
}

func readPrivateRegularFile(path string, mode os.FileMode, maximum int64) ([]byte, error) {
	file, size, err := inspectPrivateRegularFile(path, mode, maximum)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || int64(len(data)) > maximum || int64(len(data)) != size {
		return nil, fmt.Errorf("file size must be between 1 and %d bytes", maximum)
	}
	return data, nil
}

func inspectPrivateRegularFile(path string, mode os.FileMode, maximum int64) (*os.File, int64, error) {
	if !canonicalAbsolutePath(path) {
		return nil, 0, errors.New("path is not canonical and absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, 0, errors.New("path contains a symlink or cannot be resolved")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 0, err
	}
	file := os.NewFile(uintptr(fd), path)
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, 0, err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Uid != uint32(os.Geteuid()) || os.FileMode(stat.Mode).Perm() != mode {
		file.Close()
		return nil, 0, fmt.Errorf("must be an effective-user-owned regular file with mode %04o", mode)
	}
	if stat.Size < 1 || stat.Size > maximum {
		file.Close()
		return nil, 0, fmt.Errorf("file size must be between 1 and %d bytes", maximum)
	}
	return file, stat.Size, nil
}

func validatePrivateDirectory(path string) error {
	if !canonicalAbsolutePath(path) {
		return errors.New("path is not canonical and absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("path contains a symlink or cannot be resolved")
	}
	var stat syscall.Stat_t
	if err := syscall.Lstat(path, &stat); err != nil {
		return err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFDIR || stat.Uid != uint32(os.Geteuid()) || os.FileMode(stat.Mode).Perm() != 0o700 {
		return errors.New("must be an effective-user-owned directory with mode 0700")
	}
	return nil
}

func canonicalAbsolutePath(value string) bool {
	return value != "" && filepath.IsAbs(value) && filepath.Clean(value) == value && strings.IndexByte(value, 0) < 0
}

func rejectDuplicateNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := scanJSONValue(decoder); err != nil {
		return err
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON data")
	}
	return nil
}

func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	if delimiter == '{' {
		seen := map[string]struct{}{}
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name := nameToken.(string)
			if _, exists := seen[name]; exists {
				return fmt.Errorf("duplicate field %q", name)
			}
			seen[name] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	}
	if delimiter == '[' {
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	}
	return errors.New("invalid JSON delimiter")
}
