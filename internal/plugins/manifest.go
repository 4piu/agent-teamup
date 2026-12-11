package plugins

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	slashpath "path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	jsonSchema2020URI = "https://json-schema.org/draft/2020-12/schema"
	maxSchemaDepth    = 64
	maxSchemaNodes    = 8192
	maxJSONDepth      = 128
)

var ErrInvalidManifest = errors.New("invalid plugin manifest")

// Lack of execute access makes the entrypoint invalid. Other filesystem
// errors must remain available to callers that distinguish storage failures.
var errEntrypointNotExecutable = errors.New("entrypoint is not executable by the effective user")

// LoadManifest reads and validates a manifest without executing its
// entrypoint. The returned manifest and executable paths are canonical and
// absolute.
func LoadManifest(path string) (Manifest, error) {
	canonicalPath, data, err := readManifest(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	manifest, err := decodeManifest(data)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: plugin manifest %q: %w", ErrInvalidManifest, canonicalPath, err)
	}
	manifest.Path = canonicalPath
	manifest.Entrypoint.Executable, err = resolveExecutable(canonicalPath, manifest.Entrypoint.Executable, true)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: plugin manifest %q entrypoint: %w", ErrInvalidManifest, canonicalPath, err)
	}
	return manifest, nil
}

func readManifest(path string) (string, []byte, error) {
	if path == "" || strings.IndexByte(path, 0) >= 0 {
		return "", nil, errors.New("plugin manifest path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve plugin manifest path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", nil, fmt.Errorf("resolve plugin manifest path: %w", err)
	}
	canonical = filepath.Clean(canonical)
	data, err := readManifestFile(canonical)
	if err != nil {
		return "", nil, err
	}
	return canonical, data, nil
}

// readManifestFile reads a manifest through one open handle: it must be a
// regular file within the size limit, and no more than the limit is read.
func readManifestFile(canonical string) ([]byte, error) {
	file, err := openManifest(canonical)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect plugin manifest: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("plugin manifest is not a regular file")
	}
	if info.Size() < 1 || info.Size() > MaxManifestBytes {
		return nil, fmt.Errorf("plugin manifest size must be between 1 and %d bytes", MaxManifestBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read plugin manifest: %w", err)
	}
	if len(data) > MaxManifestBytes {
		return nil, fmt.Errorf("plugin manifest exceeds %d bytes", MaxManifestBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("plugin manifest is not valid UTF-8")
	}
	return data, nil
}

// LoadBundleManifest reads the manifest of an unpacked bundle folder the
// person chose. The manifest, and the program it names, may be links the
// person made: they are read as the files they lead to, and the program is
// named inside the folder, where the bundle will hold it. The folder path
// must already be canonical.
func LoadBundleManifest(directory string) (Manifest, error) {
	path := filepath.Join(directory, "manifest.json")
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: resolve plugin manifest path: %w", ErrInvalidManifest, err)
	}
	data, err := readManifestFile(filepath.Clean(target))
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	manifest, err := decodeManifest(data)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: plugin manifest %q: %w", ErrInvalidManifest, path, err)
	}
	manifest.Path = path
	manifest.Entrypoint.Executable, err = resolveBundleExecutable(directory, manifest.Entrypoint.Executable)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: plugin manifest %q entrypoint: %w", ErrInvalidManifest, path, err)
	}
	return manifest, nil
}

func resolveBundleExecutable(directory, declared string) (string, error) {
	candidate := declared
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(directory, candidate)
		if !pathWithinDirectory(directory, candidate) {
			return "", errors.New("relative executable resolves outside the manifest directory")
		}
	}
	candidate = filepath.Clean(candidate)
	target, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	if err := checkManifestExecutable(candidate, target); err != nil {
		return "", err
	}
	return candidate, nil
}

func decodeManifest(data []byte) (Manifest, error) {
	if err := rejectDuplicateNames(data); err != nil {
		return Manifest{}, err
	}
	if err := validateRequiredFields(data); err != nil {
		return Manifest{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode strict JSON: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("manifest contains trailing JSON")
	}
	if err := validateManifest(&manifest); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

func validateRequiredFields(data []byte) error {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("decode manifest object: %w", err)
	}
	if root == nil {
		return errors.New("manifest must be a JSON object")
	}
	for _, name := range []string{
		"manifest_version", "plugin_id", "component_kind", "display_name", "plugin_version",
		"protocol", "entrypoint", "operations",
	} {
		if _, present := root[name]; !present {
			return fmt.Errorf("required field %q is missing", name)
		}
	}
	if err := requireObjectFields(root["protocol"], "protocol", "min", "max"); err != nil {
		return err
	}
	if err := requireObjectFields(root["entrypoint"], "entrypoint", "executable", "arguments"); err != nil {
		return err
	}
	var operations []json.RawMessage
	if err := json.Unmarshal(root["operations"], &operations); err != nil {
		return nil // The strict typed decode below supplies the more useful type error.
	}
	for index, operation := range operations {
		if err := requireObjectFields(operation, fmt.Sprintf("operations[%d]", index),
			"id", "version", "description", "destructive", "allowed_callers", "input_schema", "result_schema"); err != nil {
			return err
		}
	}
	return nil
}

func requireObjectFields(data json.RawMessage, path string, names ...string) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil || object == nil {
		return nil // The strict typed decode below supplies the more useful type error.
	}
	for _, name := range names {
		if _, present := object[name]; !present {
			return fmt.Errorf("required field %q is missing from %s", name, path)
		}
	}
	return nil
}

func invalidWindowsSchemaPath(schema string) bool {
	return filepath.Separator == '\\' && (!filepath.IsLocal(schema) || filepath.ToSlash(schema) != schema)
}

func validateManifest(manifest *Manifest) error {
	for file, schema := range manifest.ConfigSchemas {
		if file != "templates.json" && !(strings.HasPrefix(file, "plugins/") && strings.HasSuffix(file, ".json") && filepath.Base(file) == strings.TrimPrefix(file, "plugins/")) {
			return fmt.Errorf("config_schemas: invalid config file %q", file)
		}
		if schema == "" || filepath.IsAbs(schema) || slashpath.Clean(schema) != schema || invalidWindowsSchemaPath(schema) || schema == ".." || strings.HasPrefix(schema, "../") {
			return fmt.Errorf("config_schemas %s: schema must be a bundle-relative path", file)
		}
	}

	if manifest.ManifestVersion != ManifestVersion {
		return fmt.Errorf("manifest_version must be %d", ManifestVersion)
	}
	if err := validateIdentifier(manifest.PluginID, MaxPluginIDBytes); err != nil {
		return fmt.Errorf("plugin_id: %w", err)
	}
	switch manifest.ComponentKind {
	case ComponentService, ComponentConnector, ComponentClient:
	default:
		return fmt.Errorf("unsupported component_kind %q", manifest.ComponentKind)
	}
	if err := validateLabel(manifest.DisplayName, MaxDisplayNameBytes); err != nil {
		return fmt.Errorf("display_name: %w", err)
	}
	if err := validateLabel(manifest.PluginVersion, MaxPluginVersionBytes); err != nil {
		return fmt.Errorf("plugin_version: %w", err)
	}
	if manifest.Protocol.Min < 1 || manifest.Protocol.Max < manifest.Protocol.Min ||
		manifest.Protocol.Min > PluginProtocolVersion || manifest.Protocol.Max < PluginProtocolVersion {
		return &ManifestProtocolError{}
	}
	if err := validateEntrypoint(manifest.Entrypoint); err != nil {
		return err
	}
	if err := validateManagedAdapters(manifest.ComponentKind, manifest.ManagedAdapters); err != nil {
		return err
	}
	if err := validateOperations(manifest.ComponentKind, manifest.Operations); err != nil {
		return err
	}
	if err := validatePublishedResources(manifest.ComponentKind, manifest.PublishedResources, manifest.Operations); err != nil {
		return err
	}
	if manifest.ResourceDisclosures != nil {
		canonical, err := canonicalJSONObject(manifest.ResourceDisclosures, MaxManifestBytes)
		if err != nil {
			return fmt.Errorf("resource_disclosures: %w", err)
		}
		manifest.ResourceDisclosures = canonical
	}
	return nil
}

func validatePublishedResources(kind ComponentKind, resources []PublishedResource, operations []Operation) error {
	if len(resources) > MaxPublishedResourceTypes {
		return fmt.Errorf("published_resources exceeds %d items", MaxPublishedResourceTypes)
	}
	if kind != ComponentService && len(resources) != 0 {
		return errors.New("only services may publish resources")
	}
	byOperation := make(map[string]Operation, len(operations))
	for _, operation := range operations {
		byOperation[operation.ID] = operation
	}
	seen := map[string]bool{}
	for index, resource := range resources {
		prefix := fmt.Sprintf("published_resources[%d]", index)
		if resource.Type == "" || len(resource.Type) > 32 || resource.Type != strings.ToLower(resource.Type) ||
			resource.Type[0] < 'a' || resource.Type[0] > 'z' || strings.IndexFunc(resource.Type, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') }) >= 0 {
			return fmt.Errorf("%s.type is invalid", prefix)
		}
		if seen[resource.Type] {
			return fmt.Errorf("%s.type is duplicated", prefix)
		}
		seen[resource.Type] = true
		if len(resource.IDPattern) == 0 || len(resource.IDPattern) > 128 || resource.IDPattern[0] != '^' || resource.IDPattern[len(resource.IDPattern)-1] != '$' {
			return fmt.Errorf("%s.id_pattern must be an anchored pattern of at most 128 bytes", prefix)
		}
		if _, err := regexp.Compile(resource.IDPattern); err != nil {
			return fmt.Errorf("%s.id_pattern: %w", prefix, err)
		}
		if resource.MaxActive < 1 || resource.MaxActive > 100000 {
			return fmt.Errorf("%s.max_active must be between 1 and 100000", prefix)
		}
		read := resource.ReadOperation
		operation, ok := byOperation[read.OperationID]
		if !ok || operation.Version != read.OperationVersion || operation.Destructive || !callerSetContains(operation.AllowedCallers, CallerOperator) || !callerSetContains(operation.AllowedCallers, CallerAgent) {
			return fmt.Errorf("%s.read_operation must name a non-destructive operator and agent operation at its declared version", prefix)
		}
		if read.IDField == "" || !schemaRequiresString(operation.InputSchema, read.IDField) ||
			!schemaRequiresString(operation.ResultSchema, "resource_id") ||
			!schemaRequiresIntegerMinimum(operation.ResultSchema, "resource_revision", 1) {
			return fmt.Errorf("%s.read_operation schemas do not satisfy the published resource handshake", prefix)
		}
	}
	return nil
}

func callerSetContains(values []CallerRole, wanted CallerRole) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func schemaProperty(schema json.RawMessage, name string) (map[string]any, bool) {
	var root struct {
		Required   []string                  `json:"required"`
		Properties map[string]map[string]any `json:"properties"`
	}
	if json.Unmarshal(schema, &root) != nil {
		return nil, false
	}
	required := false
	for _, field := range root.Required {
		if field == name {
			required = true
			break
		}
	}
	value, ok := root.Properties[name]
	return value, ok && required
}
func schemaRequiresString(schema json.RawMessage, name string) bool {
	p, ok := schemaProperty(schema, name)
	return ok && p["type"] == "string"
}
func schemaRequiresIntegerMinimum(schema json.RawMessage, name string, minimum float64) bool {
	p, ok := schemaProperty(schema, name)
	if !ok || p["type"] != "integer" {
		return false
	}
	value, ok := p["minimum"].(float64)
	return ok && value >= minimum
}

func validateEntrypoint(entrypoint Entrypoint) error {
	if entrypoint.Executable == "" || !utf8.ValidString(entrypoint.Executable) || strings.IndexByte(entrypoint.Executable, 0) >= 0 {
		return errors.New("entrypoint.executable must be a non-empty UTF-8 path without NUL")
	}
	if entrypoint.Arguments == nil {
		return errors.New("entrypoint.arguments is required")
	}
	if len(entrypoint.Arguments) > MaxEntrypointArguments {
		return fmt.Errorf("entrypoint.arguments exceeds %d items", MaxEntrypointArguments)
	}
	total := 0
	for index, argument := range entrypoint.Arguments {
		if !utf8.ValidString(argument) || strings.IndexByte(argument, 0) >= 0 {
			return fmt.Errorf("entrypoint.arguments[%d] must be UTF-8 without NUL", index)
		}
		total += len(argument)
		if total > MaxEntrypointArgsBytes {
			return fmt.Errorf("entrypoint.arguments exceeds %d total bytes", MaxEntrypointArgsBytes)
		}
	}
	return nil
}

func validateManagedAdapters(kind ComponentKind, adapters []ManagedAdapter) error {
	if len(adapters) > MaxManagedAdapters {
		return fmt.Errorf("managed_adapters exceeds %d items", MaxManagedAdapters)
	}
	if kind != ComponentService && len(adapters) != 0 {
		return errors.New("only services may request managed adapter authority")
	}
	for index, adapter := range adapters {
		if err := validateManagedAdapterName(adapter.AdapterID, 128, false); err != nil {
			return fmt.Errorf("managed_adapters[%d].adapter_id: %w", index, err)
		}
		if err := validateManagedAdapterName(adapter.AdapterVersion, 128, false); err != nil {
			return fmt.Errorf("managed_adapters[%d].adapter_version: %w", index, err)
		}
		if err := validateManagedAdapterName(adapter.SubjectNamespace, 128, true); err != nil {
			return fmt.Errorf("managed_adapters[%d].subject_namespace: %w", index, err)
		}
		if index > 0 && !managedAdapterLess(adapters[index-1], adapter) {
			return errors.New("managed_adapters must be sorted and duplicate-free")
		}
	}
	return nil
}

func validateManagedAdapterName(value string, maximum int, allowSlash bool) error {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return errors.New("must be a non-empty bounded name without surrounding whitespace")
	}
	previousSeparator := false
	for index, character := range value {
		alphanumeric := character >= 'a' && character <= 'z' || character >= '0' && character <= '9'
		separator := character == '.' || character == '-' || character == '_' || allowSlash && character == '/'
		if !alphanumeric && !separator || separator && (index == 0 || previousSeparator) {
			return errors.New("must use lowercase ASCII name segments")
		}
		previousSeparator = separator
	}
	if previousSeparator {
		return errors.New("must end with a letter or digit")
	}
	return nil
}

func managedAdapterLess(left, right ManagedAdapter) bool {
	if left.AdapterID != right.AdapterID {
		return left.AdapterID < right.AdapterID
	}
	if left.AdapterVersion != right.AdapterVersion {
		return left.AdapterVersion < right.AdapterVersion
	}
	return left.SubjectNamespace < right.SubjectNamespace
}

func validateOperations(kind ComponentKind, operations []Operation) error {
	if operations == nil {
		return errors.New("operations is required")
	}
	if len(operations) > MaxOperations {
		return fmt.Errorf("operations exceeds %d items", MaxOperations)
	}
	if kind != ComponentService && len(operations) != 0 {
		return errors.New("only services may declare operations")
	}
	seen := make(map[string]struct{}, len(operations))
	for index := range operations {
		operation := &operations[index]
		if err := validateIdentifier(operation.ID, MaxOperationIDBytes); err != nil {
			return fmt.Errorf("operations[%d].id: %w", index, err)
		}
		if _, exists := seen[operation.ID]; exists {
			return fmt.Errorf("duplicate operation id %q", operation.ID)
		}
		seen[operation.ID] = struct{}{}
		if operation.Version < 1 {
			return fmt.Errorf("operations[%d].version must be positive", index)
		}
		if err := validateLabel(operation.Description, MaxOperationDescriptionBytes); err != nil {
			return fmt.Errorf("operations[%d].description: %w", index, err)
		}
		if len(operation.AllowedCallers) == 0 {
			return fmt.Errorf("operations[%d].allowed_callers must be non-empty", index)
		}
		callers := make(map[CallerRole]struct{}, len(operation.AllowedCallers))
		for _, caller := range operation.AllowedCallers {
			if caller != CallerOperator && caller != CallerAgent && caller != CallerCoordinator {
				return fmt.Errorf("operations[%d] has unsupported caller %q", index, caller)
			}
			if _, exists := callers[caller]; exists {
				return fmt.Errorf("operations[%d] has duplicate caller %q", index, caller)
			}
			callers[caller] = struct{}{}
		}
		canonical, err := validateSchema(operation.InputSchema)
		if err != nil {
			return fmt.Errorf("operations[%d].input_schema: %w", index, err)
		}
		operation.InputSchema = canonical
		canonical, err = validateSchema(operation.ResultSchema)
		if err != nil {
			return fmt.Errorf("operations[%d].result_schema: %w", index, err)
		}
		operation.ResultSchema = canonical
	}
	return nil
}

func validateIdentifier(value string, maximum int) error {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return fmt.Errorf("must be a non-empty bounded identifier of at most %d bytes", maximum)
	}
	separator := false
	for index, character := range value {
		alphanumeric := character >= 'a' && character <= 'z' || character >= '0' && character <= '9'
		currentSeparator := character == '.' || character == '-' || character == '_'
		if !alphanumeric && !currentSeparator {
			return errors.New("must contain only lowercase ASCII letters, digits, '.', '-', and '_'")
		}
		if currentSeparator && (index == 0 || separator) {
			return errors.New("must use non-empty identifier segments")
		}
		separator = currentSeparator
	}
	if separator {
		return errors.New("must end with a letter or digit")
	}
	return nil
}

func validateLabel(value string, maximum int) error {
	if value == "" || len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return fmt.Errorf("must be non-empty trimmed UTF-8 of at most %d bytes", maximum)
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

func resolveExecutable(manifestPath, declared string, checkResolvedContainment bool) (string, error) {
	manifestDirectory := filepath.Dir(manifestPath)
	candidate := declared
	relative := !filepath.IsAbs(candidate)
	if relative {
		candidate = filepath.Join(manifestDirectory, candidate)
		if !pathWithinDirectory(manifestDirectory, candidate) {
			return "", errors.New("relative executable resolves outside the manifest directory")
		}
	}
	canonical, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	canonical, err = filepath.Abs(canonical)
	if err != nil {
		return "", fmt.Errorf("resolve executable: %w", err)
	}
	canonical = filepath.Clean(canonical)
	if relative && checkResolvedContainment && !pathWithinDirectory(manifestDirectory, canonical) {
		return "", errors.New("relative executable resolves outside the manifest directory")
	}
	if err := checkManifestExecutable(canonical, canonical); err != nil {
		return "", err
	}
	return canonical, nil
}

func pathWithinDirectory(directory, path string) bool {
	rel, err := filepath.Rel(directory, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func canonicalJSONObject(input []byte, maximum int) (json.RawMessage, error) {
	if len(input) == 0 || len(input) > maximum {
		return nil, fmt.Errorf("must be a JSON object no larger than %d bytes", maximum)
	}
	if err := rejectDuplicateNames(input); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON object: %w", err)
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, errors.New("must be a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("contains trailing JSON")
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(canonical) > maximum {
		return nil, fmt.Errorf("canonical JSON exceeds %d bytes", maximum)
	}
	return canonical, nil
}

type rejectingSchemaLoader struct{}

func (rejectingSchemaLoader) Load(target string) (any, error) {
	return nil, fmt.Errorf("external schema loading is disabled: %s", target)
}

func validateSchema(input json.RawMessage) (canonical json.RawMessage, err error) {
	canonical, _, err = compileSchema(input)
	return canonical, err
}

type schemaValidator interface {
	Validate(any) error
}

func compileSchema(input json.RawMessage) (canonical json.RawMessage, validator schemaValidator, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			canonical = nil
			validator = nil
			err = fmt.Errorf("schema compiler panic: %v", recovered)
		}
	}()
	canonical, err = canonicalJSONObject(input, MaxOperationSchemaBytes)
	if err != nil {
		return nil, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(canonical))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, err
	}
	if err := validateSchemaValue(value, 0, new(int)); err != nil {
		return nil, nil, err
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(canonical))
	if err != nil {
		return nil, nil, fmt.Errorf("decode schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(rejectingSchemaLoader{})
	const resource = "urn:teamup:plugin-operation-schema"
	if err := compiler.AddResource(resource, document); err != nil {
		return nil, nil, fmt.Errorf("add schema: %w", err)
	}
	compiled, err := compiler.Compile(resource)
	if err != nil {
		return nil, nil, fmt.Errorf("compile Draft 2020-12 schema: %w", err)
	}
	return canonical, compiled, nil
}

func validateSchemaValue(value any, depth int, nodes *int) error {
	if depth > maxSchemaDepth {
		return fmt.Errorf("schema exceeds maximum depth %d", maxSchemaDepth)
	}
	*nodes++
	if *nodes > maxSchemaNodes {
		return fmt.Errorf("schema exceeds maximum node count %d", maxSchemaNodes)
	}
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch key {
			case "$schema":
				dialect, ok := child.(string)
				if !ok || dialect != jsonSchema2020URI {
					return errors.New("$schema must name the canonical Draft 2020-12 dialect")
				}
			case "$ref", "$dynamicRef":
				target, ok := child.(string)
				if !ok || !strings.HasPrefix(target, "#") {
					return fmt.Errorf("%s must be a fragment-only local reference", key)
				}
			}
			if err := validateSchemaValue(child, depth+1, nodes); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range typed {
			if err := validateSchemaValue(child, depth+1, nodes); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectDuplicateNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var visit func(int) error
	visit = func(depth int) error {
		if depth > maxJSONDepth {
			return fmt.Errorf("JSON exceeds maximum depth %d", maxJSONDepth)
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]struct{}{}
			for decoder.More() {
				nameToken, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := nameToken.(string)
				if !ok {
					return errors.New("invalid JSON object member")
				}
				if _, duplicate := seen[name]; duplicate {
					return fmt.Errorf("duplicate JSON field %q", name)
				}
				seen[name] = struct{}{}
				if err := visit(depth + 1); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := visit(depth + 1); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return errors.New("invalid JSON delimiter")
		}
	}
	if err := visit(0); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("JSON contains trailing data")
	}
	return nil
}

// ManifestProtocolError distinguishes a validly decoded unsupported protocol.
type ManifestProtocolError struct{}

func (*ManifestProtocolError) Error() string {
	return fmt.Sprintf("protocol range must include version %d", PluginProtocolVersion)
}
