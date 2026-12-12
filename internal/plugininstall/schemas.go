package plugininstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

type HostSchema struct {
	BundleID, File, Path string
	Schema, Defaults     []byte
	Problem              string
}

// DeclaredConfigSchemas reads selected bundle files only. Disabled selections
// still declare schemas; no enablement or room database is consulted.
func DeclaredConfigSchemas(projectRoot string) ([]HostSchema, error) {
	doc, err := toolchain.Read(projectRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(doc.Plugins))
	for id := range doc.Plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []HostSchema
	for _, id := range ids {
		selected := doc.Plugins[id]
		manifestPath := filepath.Join(projectRoot, selected.Manifest)
		manifest, err := plugins.LoadManifest(manifestPath)
		if err != nil {
			out = append(out, HostSchema{BundleID: id, Path: "manifest.json", Problem: err.Error()})
			continue
		}
		files := make([]string, 0, len(manifest.ConfigSchemas))
		for file := range manifest.ConfigSchemas {
			files = append(files, file)
		}
		sort.Strings(files)
		for _, file := range files {
			rel := manifest.ConfigSchemas[file]
			entry := HostSchema{BundleID: id, File: file, Path: rel}
			entry.Schema, err = os.ReadFile(filepath.Join(filepath.Dir(manifestPath), rel))
			if err != nil {
				entry.Problem = err.Error()
			} else if file == templatesFile {
				defaultsPath := filepath.Join(filepath.Dir(manifestPath), defaultsDirectory, templatesFile)
				entry.Defaults, err = readSourceMember(defaultsPath, configprovider.MaxJSONSectionBytes)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					entry.Problem = fmt.Sprintf("%s/%s: %v", defaultsDirectory, templatesFile, err)
				}
			}
			out = append(out, entry)
		}
	}
	owners := map[string][]int{}
	for i, e := range out {
		if e.File != "" {
			owners[e.File] = append(owners[e.File], i)
		}
	}
	for file, indices := range owners {
		if len(indices) > 1 {
			for _, i := range indices {
				out[i].Problem = fmt.Sprintf("more than one selected bundle declares %s", file)
			}
		}
	}
	return out, nil
}

// PluginSettingsDisplay combines the selected bundles' settings schemas with
// the supplied configuration values, using the schema defaults for absent keys.
func PluginSettingsDisplay(root string, values map[string]json.RawMessage) (map[string]configprovider.PluginSettingsSection, error) {
	schemas, err := DeclaredConfigSchemas(root)
	if err != nil {
		return nil, err
	}
	display := make(map[string]configprovider.PluginSettingsSection)
	for _, schema := range schemas {
		if schema.Problem != "" || schema.File != configprovider.PluginFile(schema.BundleID) {
			continue
		}
		if configprovider.CheckHostSchema(schema.Schema) != nil {
			continue
		}
		entries, err := configprovider.PluginSettings(schema.Schema, values[schema.BundleID])
		if err != nil {
			continue
		}
		display[schema.BundleID] = configprovider.PluginSettingsSection{
			Short: configprovider.PluginShortName(schema.BundleID), File: schema.File, Entries: entries,
		}
	}
	return display, nil
}
