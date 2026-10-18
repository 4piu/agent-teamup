//go:build linux

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"syscall"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
)

type LifecycleSettings struct{ ConfigPath, LockPath string }

func (s LifecycleSettings) Get(ctx context.Context) (httpapi.LifecycleSettingState, error) {
	state, _, err := readLifecycleSetting(s.ConfigPath)
	return state, err
}

func (s LifecycleSettings) CompareAndSet(ctx context.Context, expected json.RawMessage, value string) (httpapi.LifecycleSettingState, error) {
	choice, err := plugins.ParseAgentsAfterServerRestart(value)
	if err != nil {
		return httpapi.LifecycleSettingState{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, s.LockPath)
	if err != nil {
		if ctx.Err() != nil {
			return httpapi.LifecycleSettingState{}, httpapi.ErrLifecycleBusy
		}
		return httpapi.LifecycleSettingState{}, err
	}
	defer lock.Release()
	if err := ctx.Err(); err != nil {
		return httpapi.LifecycleSettingState{}, httpapi.ErrLifecycleBusy
	}
	state, config, err := readLifecycleSetting(s.ConfigPath)
	if err != nil {
		return httpapi.LifecycleSettingState{}, err
	}
	current := json.RawMessage([]byte(`"last_state"`))
	if state.State == "valid" && state.Source == "config" {
		current = json.RawMessage([]byte(`"` + state.Value + `"`))
	}
	if state.State == "invalid" {
		current = state.Stored
	}
	if !jsonValueEqual(current, expected) {
		return httpapi.LifecycleSettingState{}, &httpapi.SettingChangedError{Current: state}
	}
	if err := ctx.Err(); err != nil {
		return httpapi.LifecycleSettingState{}, httpapi.ErrLifecycleBusy
	}
	config.AgentsAfterServerRestart = choice
	if err := writeConfig(s.ConfigPath, config); err != nil {
		return httpapi.LifecycleSettingState{}, err
	}
	return httpapi.LifecycleSettingState{State: "valid", Value: value, Source: "config"}, nil
}

func readLifecycleSetting(path string) (httpapi.LifecycleSettingState, projectConfig, error) {
	data, err := readLifecycleConfigBytes(path)
	if err != nil {
		return httpapi.LifecycleSettingState{}, projectConfig{}, httpapi.ErrConfigUnavailable
	}
	fields, err := rawObject(data)
	if err != nil {
		return httpapi.LifecycleSettingState{}, projectConfig{}, httpapi.ErrConfigUnavailable
	}
	raw, present := fields["agents_after_server_restart"]
	if !present {
		config, err := decodeConfig(data)
		if err != nil {
			return httpapi.LifecycleSettingState{}, projectConfig{}, httpapi.ErrConfigUnavailable
		}
		return httpapi.LifecycleSettingState{State: "valid", Value: "last_state", Source: "default"}, config, nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if choice, e := plugins.ParseAgentsAfterServerRestart(text); e == nil {
			config, e := decodeConfig(data)
			if e != nil {
				return httpapi.LifecycleSettingState{}, projectConfig{}, httpapi.ErrConfigUnavailable
			}
			return httpapi.LifecycleSettingState{State: "valid", Value: string(choice), Source: "config"}, config, nil
		}
	}
	fields["agents_after_server_restart"] = json.RawMessage(`"last_state"`)
	sanitized, _ := json.Marshal(fields)
	config, e := decodeConfig(sanitized)
	if e != nil {
		return httpapi.LifecycleSettingState{}, projectConfig{}, httpapi.ErrConfigUnavailable
	}
	return httpapi.LifecycleSettingState{State: "invalid", Stored: append(json.RawMessage(nil), raw...)}, config, nil
}

func readLifecycleConfigBytes(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Mode&0o077 != 0 || st.Size > maxProjectConfigBytes {
		return nil, errors.New("unsafe project config metadata")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxProjectConfigBytes+1))
	if err != nil || len(b) > maxProjectConfigBytes {
		return nil, errors.New("invalid project config size")
	}
	return b, nil
}
func rawObject(data []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("not object")
	}
	m := map[string]json.RawMessage{}
	for d.More() {
		t, e := d.Token()
		if e != nil {
			return nil, e
		}
		n, ok := t.(string)
		if !ok || m[n] != nil {
			return nil, errors.New("duplicate")
		}
		var r json.RawMessage
		if d.Decode(&r) != nil {
			return nil, errors.New("invalid")
		}
		m[n] = r
	}
	if _, err = d.Token(); err != nil {
		return nil, err
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, errors.New("trailing")
	}
	return m, nil
}
func jsonValueEqual(a, b json.RawMessage) bool {
	var x, y any
	da := json.NewDecoder(bytes.NewReader(a))
	db := json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
