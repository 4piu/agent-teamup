package configprovider

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// HostSchema is a bundle's declaration, supplied without a database lookup.
type HostSchema struct {
	Host, Path string
	Schema     []byte
	Defaults   []byte
	Problem    string
}

// Classify is shared by parent preflight and child startup. Configuration
// file defects refuse reload atomically; bundle defects remain isolated.
func Classify(problem Problem) bool {
	return problem.File == settingsFile && problem.Kind == FileProblem
}

func Refusals(problems []Problem) []Problem {
	var out []Problem
	for _, p := range problems {
		if Classify(p) {
			out = append(out, p)
		}
	}
	return out
}

type localSchemaLoader struct{}

func (localSchemaLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("external schema reference %q is not supported", url)
}

func compileSchema(data []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	// The Web UI settings use the standard URI and IP formats as checks.
	// Other schemas retain their declared dialect's format behavior.
	if object, ok := doc.(map[string]any); ok && object["$id"] == "urn:teamup:webui-settings" {
		c.AssertFormat()
	}
	c.UseLoader(localSchemaLoader{})
	const id = "urn:teamup:host-config"
	if err = c.AddResource(id, doc); err != nil {
		return nil, err
	}
	return c.Compile(id)
}

func schemaValidator(schema *jsonschema.Schema) Validator {
	return func(data []byte) []Problem {
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return []Problem{{Reason: err.Error()}}
		}
		err = schema.Validate(value)
		if err == nil {
			return nil
		}
		var ve *jsonschema.ValidationError
		if !errors.As(err, &ve) {
			return []Problem{{Reason: err.Error()}}
		}
		var out []Problem
		var leaves func(*jsonschema.ValidationError)
		leaves = func(e *jsonschema.ValidationError) {
			if len(e.Causes) > 0 {
				for _, cause := range e.Causes {
					leaves(cause)
				}
				return
			}
			pointer := ""
			for _, p := range e.InstanceLocation {
				pointer += schemaPointerSegment(p)
			}
			if extra, ok := e.ErrorKind.(*kind.AdditionalProperties); ok {
				properties := append([]string(nil), extra.Properties...)
				sort.Strings(properties)
				for _, property := range properties {
					out = append(out, Problem{Key: pointer + schemaPointerSegment(property), Reason: "additional property not allowed"})
				}
				return
			}
			reason := e.ErrorKind.LocalizedString(message.NewPrinter(language.English))
			if pointer == "" {
				reason = ": " + reason
			}
			out = append(out, Problem{Key: pointer, Reason: reason})
		}
		leaves(ve)
		return out
	}
}

func schemaPointerSegment(key string) string {
	return "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// schemaValidators compiles every selected declaration, including ones whose
// config file is absent. Schema defects belong to the bundle, not the room.
func schemaValidators(opts Options) (map[string]Validator, []Problem, map[string]string, map[string]bool, HostSchema) {
	var templates HostSchema
	validators := map[string]Validator{}
	for k, v := range opts.Validators {
		validators[k] = v
	}
	var files []string
	if opts.HostSchemaFiles != nil {
		files = opts.HostSchemaFiles()
	}
	var problems []Problem
	blocked := map[string]string{}
	skipped := map[string]bool{}
	owners := map[string]string{}
	if opts.HostSchemaProblems != nil {
		for _, p := range opts.HostSchemaProblems() {
			problems = append(problems, p)
			blocked[p.File] = p.String()
		}
	}
	if opts.HostSchemas == nil || opts.HostSchemaFiles == nil {
		return validators, problems, blocked, skipped, templates
	}
	sort.Strings(files)
	for _, file := range files {
		hs, ok := opts.HostSchemas(file)
		if !ok {
			continue
		}
		owners[file] = hs.Host
		if file == templatesFile {
			templates = hs
		}
		var err error
		var schema *jsonschema.Schema
		if hs.Problem != "" {
			err = errors.New(hs.Problem)
		} else {
			schema, err = compileSchema(hs.Schema)
		}
		location := "config_schemas " + hs.Path
		if err == nil && file == templatesFile && hs.Defaults != nil {
			err = CheckPluginFile(hs.Defaults)
			if err == nil {
				if problems := schemaValidator(schema)(hs.Defaults); len(problems) > 0 {
					err = errors.New(problems[0].String())
				}
			}
			location = "config-defaults/" + templatesFile
		}
		if err != nil {
			line := Problem{File: hs.Host, Reason: fmt.Sprintf("%s: %v; the host is not loaded.", location, err)}
			if blocked[hs.Host] != line.String() {
				problems = append(problems, line)
			}
			blocked[hs.Host] = line.String()
			continue
		}
		validators[schemaSection(file, hs.Host)] = schemaValidator(schema)
	}
	// One broken declaration isolates every file owned by that bundle, even
	// when its other schemas compiled successfully. Other bundles still apply.
	for file, host := range owners {
		if _, bad := blocked[host]; bad {
			skipped[file] = true
			delete(validators, schemaSection(file, host))
		}
	}
	return validators, problems, blocked, skipped, templates
}

func schemaSection(file, host string) string {
	if file == templatesFile {
		return "templates"
	}
	return "plugins/" + host
}

func (p *Provider) HostSchemaProblem(host string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	line, ok := p.state.HostProblems[host]
	return line, ok
}

// CheckHostSchema reports whether data compiles as a host's settings schema,
// exactly as the provider compiles a declared schema at room start.
func CheckHostSchema(data []byte) error {
	_, err := compileSchema(data)
	return err
}

// CheckPluginFileAgainst validates a plugin settings file against a host
// schema as the provider validates a plugin file. It returns the first
// problem in JSON pointer byte order, or nil.
func CheckPluginFileAgainst(schema, data []byte) error {
	compiled, err := compileSchema(schema)
	if err != nil {
		return err
	}
	if err := CheckPluginFile(data); err != nil {
		return err
	}
	problems := schemaValidator(compiled)(data)
	if len(problems) == 0 {
		return nil
	}
	p := slices.MinFunc(problems, func(a, b Problem) int {
		if order := strings.Compare(a.Key, b.Key); order != 0 {
			return order
		}
		return strings.Compare(a.Reason, b.Reason)
	})
	if p.Key == "" {
		return errors.New(strings.TrimPrefix(p.Reason, ": "))
	}
	return fmt.Errorf("%s: %s", p.Key, p.Reason)
}
