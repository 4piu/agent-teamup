package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
)

type channelSettingsError struct {
	path string
	err  error
}

func (e channelSettingsError) Error() string { return e.path + ": " + e.err.Error() }
func (e channelSettingsError) Unwrap() error { return e.err }

func channelSettingsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", channelSettingsError{"user config directory", err}
	}
	return filepath.Join(dir, "teamup", "settings.json"), nil
}

func readChannel() (string, error) {
	path, err := channelSettingsPath()
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		// A dangling link is an unreadable setting.
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return packageacquire.ChannelStable, nil
		}
	}
	if err != nil {
		return "", settingsError(path, err)
	}
	if !info.Mode().IsRegular() {
		return "", settingsError(path, errors.New("not a regular file"))
	}
	file, err := os.Open(path)
	if err != nil {
		return "", settingsError(path, err)
	}
	defer file.Close()
	channel, err := decodeChannel(file)
	if err != nil {
		return "", settingsError(path, err)
	}
	return channel, nil
}

func settingsError(path string, err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	return channelSettingsError{path, err}
}

func decodeChannel(r io.Reader) (string, error) {
	d := json.NewDecoder(r)
	if opening, err := d.Token(); err != nil || opening != json.Delim('{') {
		return "", errors.New("expected a JSON object")
	}
	var channel string
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return "", err
		}
		if key != "channel" {
			return "", fmt.Errorf("unknown field %q", key)
		}
		if channel != "" {
			return "", errors.New("duplicate field \"channel\"")
		}
		if err := d.Decode(&channel); err != nil {
			return "", err
		}
		if !packageacquire.ValidChannel(channel) {
			return "", errors.New("channel must be stable or dev")
		}
	}
	if closing, err := d.Token(); err != nil || closing != json.Delim('}') || !atEnd(d) {
		return "", errors.New("invalid JSON object")
	}
	if channel == "" {
		return "", errors.New("missing field \"channel\"")
	}
	return channel, nil
}

func writeChannel(channel string) error {
	path, err := channelSettingsPath()
	if err != nil {
		return err
	}
	if err := replaceChannelSettings(path, channel); err != nil {
		return settingsError(path, err)
	}
	return nil
}

func replaceChannelSettings(path, channel string) error {
	dir := filepath.Dir(path)
	if err := project.MakePrivateDirectoryTree(dir); err != nil {
		return err
	}
	file, err := project.CreatePrivateTemp(dir, ".settings-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := fmt.Fprintf(file, `{"channel":%q}`, channel); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

const channelUsage = "usage: teamup channel [stable|dev]"

func runChannel(args []string, out io.Writer) error {
	if len(args) == 0 {
		channel, err := readChannel()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, channel)
		return err
	}
	if len(args) != 1 || !packageacquire.ValidChannel(args[0]) {
		return usageError(channelUsage)
	}
	if err := writeChannel(args[0]); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "Channel: %s. Run teamup update to move this computer to its newest release.\n", args[0])
	return err
}
