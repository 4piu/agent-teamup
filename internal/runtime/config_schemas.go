//go:build linux || darwin || windows

package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// hostSchemaOptions supplies one fresh declaration snapshot per provider load.
// Its callbacks run under provider serialization, before any validation.
func hostSchemaOptions(folder string) configprovider.Options {
	var entries map[string]configprovider.HostSchema
	var problems []configprovider.Problem
	return configprovider.Options{
		PluginSelections: func() (map[string]string, error) {
			doc, err := toolchain.Read(filepath.Dir(filepath.Dir(folder)))
			if errors.Is(err, os.ErrNotExist) {
				return map[string]string{}, nil
			}
			if err != nil {
				return nil, err
			}
			out := map[string]string{}
			for id, selected := range doc.Plugins {
				out[id] = selected.Manifest + ":" + selected.BundleSHA256
			}
			return out, nil
		},
		HostSchemaFiles: func() []string {
			entries = map[string]configprovider.HostSchema{}
			problems = nil
			root := filepath.Dir(filepath.Dir(folder))
			declared, err := plugininstall.DeclaredConfigSchemas(root)
			if err != nil {
				problems = append(problems, configprovider.Problem{File: "toolchain.json", Reason: err.Error()})
			}
			for _, d := range declared {
				if d.Problem != "" {
					problems = append(problems, configprovider.Problem{File: d.BundleID, Reason: fmt.Sprintf("config_schemas %s: %s; the host is not loaded.", d.Path, d.Problem)})
				}
				if d.File != "" {
					entries[d.File] = configprovider.HostSchema{Host: d.BundleID, Path: d.Path, Schema: d.Schema, Defaults: d.Defaults, Problem: d.Problem}
				}
			}
			files := []string{}
			for file := range entries {
				files = append(files, file)
			}
			sort.Strings(files)
			return files
		},
		HostSchemas:        func(file string) (configprovider.HostSchema, bool) { s, ok := entries[file]; return s, ok },
		HostSchemaProblems: func() []configprovider.Problem { return problems },
	}
}

func checkRoomConfig(folder string) (configprovider.State, []configprovider.Problem) {
	return configprovider.CheckWithOptions(folder, hostSchemaOptions(folder))
}
