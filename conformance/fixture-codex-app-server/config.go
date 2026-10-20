package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const maxScenarioBytes = 64 << 10

type scenario struct {
	Version int                 `json:"version"`
	Methods map[string][]string `json:"methods,omitempty"`
}

var allowedActions = map[string]map[string]bool{
	"hooks/list": {
		"ok": true, "error": true, "untrusted": true, "disabled": true, "duplicate": true,
	},
	"account/read": {
		"ok": true, "error": true, "missing": true,
	},
	"model/list": {
		"ok": true, "error": true, "model_missing": true, "effort_missing": true,
		"paged": true, "duplicate_model": true, "duplicate_id": true, "duplicate_effort": true,
		"empty_effort": true, "default_effort_missing": true, "too_many_efforts": true,
		"oversized": true, "large_result": true,
	},
	"thread/start": {
		"ok": true, "error_before_effect": true, "exit_before_effect": true,
		"exit_after_effect": true, "invalid_params": true,
	},
	"thread/list": {
		"ok": true, "error": true, "invalid_params": true,
	},
	"thread/resume": {
		"ok": true, "error_before_effect": true, "exit_before_effect": true,
		"busy": true, "exit_after_load": true, "invalid_params": true,
	},
	"thread/read": {
		"ok": true, "error": true, "not_loaded": true, "exit_before_response": true,
		"complete_before_response": true, "complete_after_response": true, "settings_mismatch": true,
	},
	"thread/settings/update": {
		"ok": true, "error_before_effect": true, "invalid_params": true,
		"exit_before_effect": true, "exit_after_effect": true, "missing_notification": true,
		"mismatched_notification": true, "invalid_response": true,
	},
	"turn/start": {
		"complete": true, "fail_before_effect": true, "exit_before_effect": true,
		"accept_nondurable": true, "exit_after_accept": true,
		"durable_working": true, "exit_after_durable": true,
		"complete_lost_response": true, "invalid_params": true,
		"hold_after_durable": true,
		// A turn that fails like a provider failure: the turn ends failed with its error kind, and the thread's status is
		// systemError until the next turn starts (native behaviour observed on codex-cli 0.162.1).
		"fail_server_overloaded": true, "fail_unauthorized": true,
	},
	"turn/steer": {
		"ok": true, "complete": true, "error_before_effect": true, "invalid_params": true,
		"exit_before_effect": true, "exit_after_effect": true,
		"invalid_response": true, "wrong_response": true,
	},
	"turn/interrupt": {
		"ok": true, "error_before_effect": true, "invalid_params": true,
		"exit_before_effect": true, "exit_after_effect": true,
		"invalid_response": true, "missing_notification": true,
		"completed_notification": true,
	},
}

func defaultScenario() scenario {
	return scenario{Version: 1, Methods: make(map[string][]string)}
}

func loadScenario(path string) (scenario, error) {
	if path == "" {
		return defaultScenario(), nil
	}
	if !filepath.IsAbs(path) {
		return scenario{}, errors.New("scenario path must be absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxScenarioBytes {
		return scenario{}, errors.New("unsafe scenario file")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Getuid()) {
		return scenario{}, errors.New("scenario file must be owned by the current user")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return scenario{}, err
	}
	var result scenario
	if err := decodeStrict(data, &result); err != nil {
		return scenario{}, err
	}
	if result.Version != 1 {
		return scenario{}, errors.New("unsupported scenario version")
	}
	if result.Methods == nil {
		result.Methods = make(map[string][]string)
	}
	for method, actions := range result.Methods {
		allowed, ok := allowedActions[method]
		if !ok {
			return scenario{}, fmt.Errorf("unknown scenario method %q", method)
		}
		if len(actions) > 1000 {
			return scenario{}, errors.New("too many scenario actions")
		}
		for _, action := range actions {
			if !allowed[action] {
				return scenario{}, fmt.Errorf("invalid %s action %q", method, action)
			}
		}
	}
	return result, nil
}

func (s scenario) action(method string, occurrence int) string {
	if actions := s.Methods[method]; occurrence > 0 && occurrence <= len(actions) {
		return actions[occurrence-1]
	}
	if method == "turn/start" {
		return "complete"
	}
	return "ok"
}

func decodeStrict(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON value")
	}
	return nil
}
