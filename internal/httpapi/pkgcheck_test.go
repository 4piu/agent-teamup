package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func pkgcheckArchive(t *testing.T, change func(*tar.Header, []byte) (*tar.Header, []byte)) []byte {
	t.Helper()
	return retarArchive(t, pluginArchive(t, "fixture.pkgcheck", "1.0.0", "service", plugins.PluginProtocolVersion), change)
}

func retarArchive(t *testing.T, source []byte, change func(*tar.Header, []byte) (*tar.Header, []byte)) []byte {
	t.Helper()
	input, err := gzip.NewReader(bytes.NewReader(source))
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	tr := tar.NewReader(input)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		h, data = change(h, data)
		if h == nil {
			continue
		}
		h.Size = int64(len(data))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPKGCHECKStagingContent(t *testing.T) {
	for _, name := range []string{"notices", "entrypoint", "execute", "symlink", "defaults", "complete"} {
		t.Run(name, func(t *testing.T) {
			p, _ := packageProject(t)
			data := pkgcheckArchive(t, func(h *tar.Header, b []byte) (*tar.Header, []byte) {
				switch {
				case name == "notices" && strings.HasSuffix(h.Name, "THIRD_PARTY_NOTICES.txt"):
					return nil, nil
				case name == "entrypoint" && strings.HasSuffix(h.Name, "/fixture"):
					return nil, nil
				case name == "execute" && strings.HasSuffix(h.Name, "/fixture"):
					h.Mode = 0600
				case name == "symlink" && strings.HasSuffix(h.Name, "THIRD_PARTY_NOTICES.txt"):
					h.Typeflag = tar.TypeSymlink
					h.Linkname = "fixture"
					b = nil
				}
				return h, b
			})
			if name == "defaults" {
				data = pkgcheckServiceArchive(t, "1.0.0", "[]")
			}
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			staged, f := stageFile(t, p, "plugin.tgz", data)
			if name == "complete" {
				if f != nil || staged == nil {
					t.Fatalf("complete: %+v", f)
				}
				return
			}
			wantSourceFailure(t, f, 422, "package_invalid")
			if f.Message != "This isn't a Teamup plugin package." {
				t.Fatal(f)
			}
			w := httptest.NewRecorder()
			writeSourceError(w, *f)
			assertContractSchema(t, "/components/schemas/Error", w.Body.Bytes())
			if strings.Count(logs.String(), "teamup: package_invalid:") != 1 || f.cause == nil || !strings.Contains(logs.String(), f.cause.Error()) {
				t.Fatalf("cause not logged once: %s", &logs)
			}
			entries, err := os.ReadDir(p.stageDir())
			if err != nil || len(entries) != 0 {
				t.Fatalf("stage not empty: %v %v", entries, err)
			}
		})
	}
}

// Keep the ordinary successful stage/install path beside the content refusals.
func TestPKGCHECKCompleteInstall(t *testing.T) {
	p, _ := packageProject(t)
	staged, f := stageFile(t, p, "plugin.tgz", pluginArchive(t, "fixture.pkgcheck", "1.0.0", "service", plugins.PluginProtocolVersion))
	if f != nil {
		t.Fatal(f)
	}
	if _, f = p.installStaged(context.Background(), session.Session{}, staged.ID); f != nil {
		t.Fatal(f)
	}
}

func TestPKGCHECKPublicationErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"content", &plugininstall.ContentError{Cause: errors.New("THIRD_PARTY_NOTICES.txt disappeared")}, 422, "package_invalid"},
		{"read EIO", fmt.Errorf("%w: %w", plugins.ErrInvalidManifest, &os.PathError{Op: "read", Path: "pinned/manifest.json", Err: syscall.EIO}), 507, "storage_unavailable"},
		{"read EMFILE", fmt.Errorf("%w: %w", plugins.ErrInvalidManifest, &os.PathError{Op: "open", Path: "pinned/manifest.json", Err: syscall.EMFILE}), 507, "storage_unavailable"},
		{"storage", &os.PathError{Op: "mkdir", Path: "plugin-store", Err: syscall.ENOSPC}, 507, "storage_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := packageProject(t)
			staged, f := stageFile(t, p, "plugin.tgz", pluginArchive(t, "fixture.pkgcheck", "1.0.0", "service", plugins.PluginProtocolVersion))
			if f != nil {
				t.Fatal(f)
			}
			p.publish = func(context.Context, string, string, plugininstall.Source) (plugininstall.Result, error) {
				return plugininstall.Result{}, tc.err
			}
			_, f = p.installStaged(context.Background(), session.Session{}, staged.ID)
			wantSourceFailure(t, f, tc.status, tc.code)
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			w := httptest.NewRecorder()
			writeSourceError(w, *f)
			assertContractSchema(t, "/components/schemas/Error", w.Body.Bytes())
			if !strings.Contains(logs.String(), tc.err.Error()) {
				t.Fatalf("cause lost: %s", &logs)
			}
		})
	}
}

type pkgcheckConfigAdmin struct {
	*packageAdmin
	provider *configprovider.Provider
	contexts []configprovider.State
}

func (a *pkgcheckConfigAdmin) Enable(ctx context.Context, s session.Session, id string, r plugins.EnableRequest) (plugins.EnablementResult, error) {
	state := a.provider.Running()
	a.contexts = append(a.contexts, state)
	result, err := a.packageAdmin.Enable(ctx, s, id, r)
	if len(state.Plugins[id]) == 0 {
		result.StartFailure = "no state_dir"
	}
	return result, err
}
func (a *pkgcheckConfigAdmin) Restart(ctx context.Context, s session.Session, id string) (plugins.ProcessStatus, error) {
	state := a.provider.Running()
	a.contexts = append(a.contexts, state)
	if len(state.Plugins[id]) == 0 {
		return plugins.ProcessStatus{}, errors.New("no state_dir")
	}
	return a.packageAdmin.Restart(ctx, s, id)
}

func pkgcheckConfigOptions(root string) configprovider.Options {
	entries := map[string]configprovider.HostSchema{}
	return configprovider.Options{
		PluginSelections: func() (map[string]string, error) {
			doc, err := toolchain.Read(root)
			out := map[string]string{}
			for id, v := range doc.Plugins {
				out[id] = v.Manifest
			}
			return out, err
		},
		HostSchemaFiles: func() []string {
			entries = map[string]configprovider.HostSchema{}
			declared, err := plugininstall.DeclaredConfigSchemas(root)
			if err != nil {
				panic(err)
			}
			var files []string
			for _, d := range declared {
				entries[d.File] = configprovider.HostSchema{Host: d.BundleID, Path: d.Path, Schema: d.Schema, Problem: d.Problem}
				files = append(files, d.File)
			}
			return files
		},
		HostSchemas: func(name string) (configprovider.HostSchema, bool) { v, ok := entries[name]; return v, ok },
	}
}

func pkgcheckServiceArchive(t *testing.T, version, defaults string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	var values map[string]json.RawMessage
	_ = json.Unmarshal([]byte(defaults), &values)
	defaultValue := json.RawMessage(`"default"`)
	if value := values["state_dir"]; value != nil {
		defaultValue = value
	}
	schema := fmt.Sprintf(`{"type":"object","required":["state_dir"],"properties":{"state_dir":{"type":"string","title":"State directory","description":"Directory for worker state. Applies at the next start.","default":%s}}}`, defaultValue)
	manifest := fmt.Sprintf(`{"manifest_version":2,"plugin_id":"fixture.pkgcheck","component_kind":"service","display_name":"Fixture","plugin_version":%q,"protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"fixture","arguments":[]},"operations":[],"config_schemas":{"plugin.fixture.pkgcheck.json":"schema.json"}}`, version, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion)
	for _, f := range []struct {
		name, text string
		mode       int64
	}{
		{"manifest.json", manifest, 0600}, {"fixture", "#!/bin/sh\nexit 0\n", 0700}, {"THIRD_PARTY_NOTICES.txt", "fixture", 0600},
		{"schema.json", schema, 0600},
		{"config-defaults/", "", 0700}, {"config-defaults/settings.json", defaults, 0600},
	} {
		h := &tar.Header{Name: "bundle/" + f.name, Mode: f.mode, Size: int64(len(f.text))}
		if strings.HasSuffix(f.name, "/") {
			h.Typeflag = tar.TypeDir
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(f.text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestPKGCHECKInstallLoadsOnlyOwnSettings(t *testing.T) {
	p, base := packageProject(t)
	folder := filepath.Join(p.root, ".teamup", "config")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "templates.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	changes := 0
	opts := pkgcheckConfigOptions(p.root)
	opts.OnChange = func(configprovider.Change, configprovider.State, configprovider.State) { changes++ }
	provider, problems := configprovider.Open(folder, opts)
	if provider == nil || len(problems) != 0 {
		t.Fatal(problems)
	}
	original := fmt.Sprint(provider.Current().Problems)
	admin := &pkgcheckConfigAdmin{packageAdmin: base, provider: provider}
	p.admin = admin
	p.ConfigInstalled = func(id string) { provider.LoadPlugin(id, true) }
	install := func(version, defaults string) pluginInstallAnswer {
		t.Helper()
		staged, f := stageFile(t, p, "plugin.tgz", pkgcheckServiceArchive(t, version, defaults))
		if f != nil {
			t.Fatal(f)
		}
		value, f := p.installStaged(context.Background(), session.Session{}, staged.ID)
		if f != nil {
			t.Fatal(f)
		}
		return value.(pluginInstallAnswer)
	}
	if answer := install("1.0.0", `{"state_dir":"default"}`); answer.Outcome != "installed_and_started" {
		t.Fatal(answer)
	}
	if got := string(admin.contexts[0].Plugins["fixture.pkgcheck"]); got != `{"state_dir":"default"}` {
		t.Fatalf("start context %s", got)
	}
	if provider.FilesEdited() || changes != 1 || fmt.Sprint(provider.Current().Problems) != original {
		t.Fatalf("after install: changes=%d edited=%v problems=%v", changes, provider.FilesEdited(), provider.Current().Problems)
	}
	own := filepath.Join(folder, "plugin.fixture.pkgcheck.json")
	if err := os.WriteFile(own, []byte(`{"state_dir":"hand edited"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if answer := install("1.0.0", `{"state_dir":"default"}`); answer.Outcome != "updated_and_restarted" {
		t.Fatal(answer)
	}
	if got := string(admin.contexts[1].Plugins["fixture.pkgcheck"]); got != `{"state_dir":"hand edited"}` {
		t.Fatalf("hand edit not loaded: %s", got)
	}
	if changes != 2 || provider.FilesEdited() {
		t.Fatalf("reinstall: changes=%d edited=%v", changes, provider.FilesEdited())
	}
	// Launcher publication preserves the already applied hand edit; restart
	// remembers the new selection without emitting a redundant config event.
	data := pkgcheckServiceArchive(t, "2.0.0", `{"state_dir":"new default"}`)
	archive := filepath.Join(t.TempDir(), "plugin.tgz")
	if err := os.WriteFile(archive, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, bundle, _, clean, err := packageacquire.Unpack(archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer clean()
	if _, err := plugininstall.InstallLocal(context.Background(), p.root, bundle); err != nil {
		t.Fatal(err)
	}
	if result := provider.LoadPlugin("fixture.pkgcheck", false); result.Applied {
		t.Fatal(result)
	}
	if _, err := admin.Restart(context.Background(), session.Session{}, "fixture.pkgcheck"); err != nil {
		t.Fatal(err)
	}
	if changes != 2 || provider.FilesEdited() || string(admin.contexts[2].Plugins["fixture.pkgcheck"]) != `{"state_dir":"hand edited"}` {
		t.Fatalf("launcher: changes=%d context=%+v", changes, admin.contexts[2])
	}
	if result := provider.LoadPlugin("fixture.pkgcheck", false); result.Applied || changes != 2 {
		t.Fatal("unchanged selection loaded again")
	}
	// A schema-refused file is recorded but not handed to the service.
	// A package can no longer ship defaults its own schema refuses, so the
	// bad file is written by hand.
	if err := os.WriteFile(own, []byte(`{"state_dir":42}`), 0600); err != nil {
		t.Fatal(err)
	}
	if answer := install("3.0.0", `{"state_dir":"default"}`); answer.Outcome != "start_failed" {
		t.Fatal(answer)
	}
	if changes != 3 || provider.FilesEdited() || len(provider.Current().Problems) != len(admin.contexts[0].Problems)+1 {
		t.Fatalf("bad own file: %+v", provider.Current())
	}
	var document map[string]any
	raw, _ := json.Marshal(provider.Current().Plugins)
	json.Unmarshal(raw, &document)
	if _, ok := document["fixture.pkgcheck"]; ok {
		t.Fatal("schema-refused section applied")
	}
	if data, err := os.ReadFile(own); err != nil || string(data) != `{"state_dir":42}` {
		t.Fatalf("bad settings changed: %s %v", data, err)
	}
}

// Staging refuses a package whose declared schema is missing
// and one whose defaults fail its own schema, as any unusable package.
func TestSCHEMACHECKStagingRefusals(t *testing.T) {
	for _, name := range []string{"missing schema", "defaults fail own schema"} {
		t.Run(name, func(t *testing.T) {
			p, _ := packageProject(t)
			var data []byte
			if name == "missing schema" {
				data = retarArchive(t, pkgcheckServiceArchive(t, "1.0.0", `{"state_dir":"x"}`), func(h *tar.Header, b []byte) (*tar.Header, []byte) {
					if strings.HasSuffix(h.Name, "/schema.json") {
						return nil, nil
					}
					return h, b
				})
			} else {
				data = pkgcheckServiceArchive(t, "1.0.0", `{}`)
			}
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			_, f := stageFile(t, p, "plugin.tgz", data)
			wantSourceFailure(t, f, 422, "package_invalid")
			if f.Message != "This isn't a Teamup plugin package." {
				t.Fatal(f)
			}
			writeSourceError(httptest.NewRecorder(), *f)
			want := "config_schemas plugin.fixture.pkgcheck.json: schema.json"
			if name != "missing schema" {
				want = "config-defaults/settings.json"
			}
			if strings.Count(logs.String(), "teamup: package_invalid:") != 1 || f.cause == nil || !strings.Contains(logs.String(), want) {
				t.Fatalf("cause %q not logged once: %s", want, &logs)
			}
			entries, err := os.ReadDir(p.stageDir())
			if err != nil || len(entries) != 0 {
				t.Fatalf("stage not empty: %v %v", entries, err)
			}
		})
	}
}
