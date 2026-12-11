// Package toolchain owns the exact, project-local core and plugin selection.
package toolchain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	slashpath "path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/project"
)

const FormatVersion = 2
const Platform = runtime.GOOS + "_" + runtime.GOARCH

// Release channels a project may follow; an absent channel is stable.
const (
	ChannelStable = "stable"
	ChannelDev    = "dev"
)

const maxDocumentBytes = 1 << 20

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// manifestIDPattern is the plugin manifest ID grammar of plugins.ValidatePluginID
// (lowercase ASCII, digits, and single '.', '-', '_' between them); the plugins
// package imports this one, so the grammar is restated here.
var manifestIDPattern = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// Document is the complete project-local selection. An empty Plugins map is valid.
type Document struct {
	FormatVersion   int               `json:"format_version"`
	Platform        string            `json:"platform"`
	Channel         string            `json:"channel,omitempty"`
	Core            Core              `json:"core"`
	Plugins         map[string]Plugin `json:"plugins,omitempty"`
	PluginRevisions map[string]int64  `json:"plugin_revisions,omitempty"`
}

type Core struct {
	Source           string `json:"-"`
	Origin           Origin `json:"source"`
	SourceRef        string `json:"source_ref,omitempty"`
	Version          string `json:"version"`
	Commit           string `json:"commit"`
	BuildTime        string `json:"build_time"`
	ArchiveSHA256    string `json:"archive_sha256,omitempty"`
	ExecutableSHA256 string `json:"executable_sha256"`
}

type Plugin struct {
	Source           string `json:"-"`
	Origin           Origin `json:"source"`
	SourceRef        string `json:"source_ref,omitempty"`
	Version          string `json:"version"`
	Revision         int64  `json:"revision"`
	ArchiveSHA256    string `json:"archive_sha256,omitempty"`
	ExecutableSHA256 string `json:"executable_sha256,omitempty"`
	Manifest         string `json:"manifest"`
	ManifestSHA256   string `json:"manifest_sha256"`
	BundleSHA256     string `json:"bundle_sha256"`
}

type Origin struct {
	Kind   string  `json:"kind"`
	Path   string  `json:"path"`
	Commit *string `json:"commit"`
	Dirty  *bool   `json:"dirty"`
}

func originFor(kind, ref string) Origin {
	if kind == "dir" || kind == "file" {
		return Origin{Kind: kind, Path: ref}
	}
	return Origin{Kind: kind, Path: ref}
}

func (c Core) MarshalJSON() ([]byte, error) {
	type wire Core
	if c.Origin.Kind == "" {
		c.Origin = originFor(c.Source, c.SourceRef)
	}
	return json.Marshal(wire(c))
}

func (c *Core) UnmarshalJSON(data []byte) error {
	type wire Core
	var value wire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	*c = Core(value)
	c.Source = c.Origin.Kind
	c.SourceRef = c.Origin.Path
	return nil
}

func (p Plugin) MarshalJSON() ([]byte, error) {
	type wire Plugin
	if p.Origin.Kind == "" {
		p.Origin = originFor(p.Source, p.SourceRef)
	}
	return json.Marshal(wire(p))
}

func (p *Plugin) UnmarshalJSON(data []byte) error {
	type wire Plugin
	var value wire
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	*p = Plugin(value)
	p.Source = p.Origin.Kind
	p.SourceRef = p.Origin.Path
	return nil
}

// ProgramName returns the platform's executable filename for a Teamup program.
func ProgramName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func Path(root string) string { return filepath.Join(root, ".teamup", "toolchain.json") }

// Read accepts only a regular, owned project pin with a strict v1 schema.
func Read(root string) (Document, error) {
	if err := validateRoot(root); err != nil {
		return Document{}, err
	}
	path := Path(root)
	info, err := os.Stat(path)
	if err != nil {
		return Document{}, err
	}
	if err := checkRegular(info); err != nil {
		return Document{}, fmt.Errorf("toolchain %s: %w", path, err)
	}
	if info.Size() > maxDocumentBytes {
		return Document{}, errors.New("toolchain exceeds size limit")
	}
	data, err := readPin(path)
	if err != nil {
		return Document{}, err
	}
	if len(data) > maxDocumentBytes {
		return Document{}, errors.New("toolchain exceeds size limit")
	}
	if err := rejectDuplicateKeys(data); err != nil {
		return Document{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var doc Document
	wire := struct {
		*Document
		Channel json.RawMessage `json:"channel"`
	}{Document: &doc}
	if err := decoder.Decode(&wire); err != nil {
		return Document{}, fmt.Errorf("decode toolchain: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Document{}, errors.New("toolchain has trailing data")
	}
	if wire.Channel != nil {
		if err := json.Unmarshal(wire.Channel, &doc.Channel); err != nil || bytes.Equal(wire.Channel, []byte("null")) {
			return Document{}, fmt.Errorf("unsupported channel %s", wire.Channel)
		}
		if doc.Channel == "" {
			return Document{}, errors.New("unsupported channel ")
		}
	}
	if err := doc.Validate(); err != nil {
		return Document{}, err
	}
	if doc.Plugins == nil {
		doc.Plugins = map[string]Plugin{}
	}
	if doc.PluginRevisions == nil {
		doc.PluginRevisions = map[string]int64{}
	}
	return doc, nil
}

// Update modifies an existing selection and publishes a same-directory atomic
// replacement. The callback runs while an exclusive project-local file lock is held.
func Update(root string, change func(*Document) error) error {
	if change == nil {
		return errors.New("nil toolchain update")
	}
	unlock, err := lock(root)
	if err != nil {
		return err
	}
	defer unlock()
	doc, err := Read(root)
	if err != nil {
		return err
	}
	original := cloneDocument(doc)
	if err := change(&doc); err != nil {
		return err
	}
	if reflect.DeepEqual(doc, original) {
		return nil
	}
	return write(root, doc, false)
}

func cloneDocument(doc Document) Document {
	clone := doc
	clone.Plugins = make(map[string]Plugin, len(doc.Plugins))
	for id, plugin := range doc.Plugins {
		clone.Plugins[id] = plugin
	}
	clone.PluginRevisions = make(map[string]int64, len(doc.PluginRevisions))
	for id, revision := range doc.PluginRevisions {
		clone.PluginRevisions[id] = revision
	}
	return clone
}

// Create publishes the initial selection and refuses to replace an existing pin.
func Create(root string, doc Document) error {
	unlock, err := lock(root)
	if err != nil {
		return err
	}
	defer unlock()
	return write(root, doc, true)
}

// ReleaseChannel is the channel the project follows: stable unless recorded.
func (doc Document) ReleaseChannel() string {
	if doc.Channel == "" {
		return ChannelStable
	}
	return doc.Channel
}

func (doc Document) Validate() error {
	if doc.Channel != "" && doc.Channel != ChannelStable && doc.Channel != ChannelDev {
		return fmt.Errorf("unsupported channel %s", doc.Channel)
	}
	if len(doc.Plugins) > 256 || len(doc.PluginRevisions) > 256 {
		return errors.New("toolchain plugin selection limit exceeded")
	}
	if doc.FormatVersion != FormatVersion {
		return fmt.Errorf("unsupported toolchain format_version %d", doc.FormatVersion)
	}
	if doc.Platform != Platform {
		return fmt.Errorf("unsupported toolchain platform %q", doc.Platform)
	}
	if doc.Core.Source != "local" && doc.Core.Source != "release" && doc.Core.Source != "url" && doc.Core.Source != "dir" && doc.Core.Source != "file" {
		return errors.New("invalid core source")
	}
	if err := validateSourceRef(doc.Core.Source, doc.Core.SourceRef); err != nil {
		return fmt.Errorf("core source: %w", err)
	}
	for _, value := range []string{doc.Core.Version, doc.Core.Commit, doc.Core.BuildTime} {
		if !safeIdentity(value) {
			return errors.New("invalid core build identity")
		}
	}
	if !digestPattern.MatchString(doc.Core.ExecutableSHA256) {
		return errors.New("invalid core executable_sha256")
	}
	if (doc.Core.Source == "release" || doc.Core.Source == "url") && !digestPattern.MatchString(doc.Core.ArchiveSHA256) {
		return errors.New("downloaded core requires archive_sha256")
	}
	if doc.Core.Source == "local" && doc.Core.ArchiveSHA256 != "" {
		return errors.New("local core cannot claim release archive_sha256")
	}
	for id, plugin := range doc.Plugins {
		if !idPattern.MatchString(id) || len(id) > 128 {
			return fmt.Errorf("invalid plugin ID %q", id)
		}
		if plugin.Source != "local" && plugin.Source != "release" && plugin.Source != "url" && plugin.Source != "dir" && plugin.Source != "file" && plugin.Source != "upload" {
			return fmt.Errorf("plugin %q has invalid source", id)
		}
		if err := validateSourceRef(plugin.Source, plugin.SourceRef); err != nil {
			return fmt.Errorf("plugin %q source: %w", id, err)
		}
		if !safeIdentity(plugin.Version) {
			return fmt.Errorf("plugin %q has invalid version", id)
		}
		if plugin.Revision <= 0 {
			return fmt.Errorf("plugin %q has invalid revision", id)
		}
		if doc.PluginRevisions[id] != plugin.Revision {
			return fmt.Errorf("plugin %q revision does not match ledger", id)
		}
		if !digestPattern.MatchString(plugin.ManifestSHA256) {
			return fmt.Errorf("plugin %q has invalid manifest_sha256", id)
		}
		if !digestPattern.MatchString(plugin.BundleSHA256) {
			return fmt.Errorf("plugin %q has invalid bundle_sha256", id)
		}
		if (plugin.Source == "release" || plugin.Source == "url" || plugin.Source == "upload") && !digestPattern.MatchString(plugin.ArchiveSHA256) {
			return fmt.Errorf("downloaded plugin %q requires archive_sha256", id)
		}
		if plugin.Source != "release" && plugin.Source != "url" && plugin.Source != "upload" && plugin.ArchiveSHA256 != "" {
			return fmt.Errorf("plugin %q cannot claim release archive_sha256", id)
		}
		if plugin.ExecutableSHA256 != "" && !digestPattern.MatchString(plugin.ExecutableSHA256) {
			return fmt.Errorf("plugin %q has invalid executable_sha256", id)
		}
		if !digestPattern.MatchString(plugin.ExecutableSHA256) {
			return fmt.Errorf("managed plugin %q requires executable_sha256", id)
		}
		if !safeManagedManifest(plugin.Manifest) {
			return fmt.Errorf("plugin %q has an invalid manifest path; reinstall the plugin", id)
		}
	}
	for id, revision := range doc.PluginRevisions {
		if !idPattern.MatchString(id) || len(id) > 128 || revision <= 0 {
			return fmt.Errorf("invalid plugin revision ledger entry %q", id)
		}
	}
	return nil
}

// validateSourceRef checks the recorded origin path: an
// absolute path for dir, file and local, the HTTPS address for url, and the
// package selector for release.
func validateSourceRef(source, reference string) error {
	switch source {
	case "dir", "file", "local":
		if reference == "" || !filepath.IsAbs(reference) || filepath.Clean(reference) != reference {
			return errors.New("source path must be absolute and canonical")
		}
	case "release":
		if !validReleaseSelector(reference) {
			return errors.New("source_ref must be the release selector")
		}
	case "upload":
		if !ValidUploadName(reference) {
			return errors.New("source path must be a file name")
		}
	case "url":
		parsed, err := url.Parse(reference)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || strings.ContainsAny(reference, "?#") || len(reference) > 2048 {
			return errors.New("source_ref must be a bounded HTTPS URL without credentials, query, or fragment")
		}
	}
	return nil
}

// validReleaseSelector accepts <name>@<version>: <name> is core or a plugin
// manifest ID, <version> is non-empty with no whitespace, "/" or "@".
func validReleaseSelector(reference string) bool {
	name, version, ok := strings.Cut(reference, "@")
	if !ok || len(reference) > 2048 {
		return false
	}
	if !manifestIDPattern.MatchString(name) || len(name) > 128 {
		return false
	}
	return version != "" && !strings.ContainsAny(version, "/@") && strings.IndexFunc(version, unicode.IsSpace) < 0
}

// VerifyCore checks the embedded build identity of the program selected for launch.
func VerifyCore(root, pinned string) error {
	_, err := CoreForLaunch(root, pinned)
	return err
}

// CoreForLaunch returns the exact executable whose identity it checked.
func CoreForLaunch(root, pinned string) (string, error) {
	path, err := prepareCoreCopy(root, pinned)
	if err != nil {
		return "", err
	}
	if err := VerifyCoreIdentity(root, path); err != nil {
		return "", err
	}
	return path, nil
}

// VerifyCoreIdentity checks an executable already selected by the caller.
func VerifyCoreIdentity(root, path string) error {
	doc, err := Read(root)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if err := checkRegular(info); err != nil {
		return fmt.Errorf("core executable: %w", err)
	}
	if !isExecutable(path, info) {
		return errors.New("core executable is not executable")
	}
	identity, err := ProbeCore(path)
	if err != nil {
		return err
	}
	if identity.Version != doc.Core.Version || identity.Commit != doc.Core.Commit || identity.BuildTime != doc.Core.BuildTime {
		return errors.New("core executable build identity does not match toolchain")
	}
	return nil
}

func SHA256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// SHA256RegularFile hashes a person's source file: the handle is checked to be
// a regular file before any byte is read, and no more than limit bytes are
// read, so a pipe or a file that grows cannot hold the install.
func SHA256RegularFile(path string, limit int64) (string, error) {
	file, info, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if info.Size() > limit {
		return "", fmt.Errorf("%s is larger than the limit of at most %d bytes", path, limit)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("%s is larger than the limit of at most %d bytes", path, limit)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func safeIdentity(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func safeManagedManifest(path string) bool {
	if filepath.IsAbs(path) || slashpath.Clean(path) != path || strings.Contains(path, "\\") {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) < 6 || parts[0] != ".teamup" || parts[1] != "programs" || parts[2] != "plugins" || parts[len(parts)-1] != "manifest.json" {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func validateRoot(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("project root must be a clean absolute path")
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("project root is not a real directory")
	}
	teamup := filepath.Join(root, ".teamup")
	info, err = os.Stat(teamup)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New(".teamup must be a directory; move the current item aside")
	}
	if _, err := project.ReadBinding(filepath.Join(teamup, "project.json")); err != nil {
		return fmt.Errorf("project binding: %w", err)
	}
	return nil
}

func rejectDuplicateKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var walk func() error
	walk = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("invalid object key")
				}
				if seen[name] {
					return fmt.Errorf("duplicate JSON key %q", name)
				}
				seen[name] = true
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := walk(); err != nil {
					return err
				}
			}
			_, err := decoder.Token()
			return err
		default:
			return errors.New("unexpected JSON delimiter")
		}
	}
	return walk()
}

// ValidUploadName validates the displayed, untrusted upload origin. It is never
// used as a filesystem path.
func ValidUploadName(name string) bool {
	return len(name) > 0 && len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

func checkRegular(info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("must be a regular file; move the current item aside")
	}
	return nil
}
