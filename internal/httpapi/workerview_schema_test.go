package httpapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Contract sources are development documents and aren't shipped with the binary.
// In a worktree, set TEAMUP_WORKERVIEW_INTERFACE to the frozen interface file.
func TestWorkerviewSchemaMatchesInterface(t *testing.T) {
	path := os.Getenv("TEAMUP_WORKERVIEW_INTERFACE")
	if path == "" {
		path = filepath.Join("..", "..", "dev-notes", "implementation", "interfaces", "workerview.yaml")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skip("frozen interface absent from checkout; set TEAMUP_WORKERVIEW_INTERFACE")
	} else if err != nil {
		t.Fatal(err)
	}
	const program = `import json, sys, yaml
with open(sys.argv[1]) as source:
    interface = yaml.safe_load(source)
copy = json.load(sys.stdin)
def normalize(value):
    if isinstance(value, list):
        return [normalize(item) for item in value]
    if not isinstance(value, dict):
        return value
    if '$ref' in value:
        target = interface
        for name in value['$ref'].split('/')[1:]:
            target = target[name]
        return normalize(target)
    result = {}
    for key, item in value.items():
        if key == 'description' or (key == 'required' and not item):
            continue
        result[key] = sorted(item) if key in ('required', 'enum') or (key == 'type' and isinstance(item,list)) else normalize(item)
    return result
expected = normalize(interface['components']['schemas']['ConversationAnswer'])
actual = normalize(copy['$defs']['answer'])
if actual != expected:
    sys.exit('ConversationAnswer differs from frozen interface:\nexpected '+json.dumps(expected,sort_keys=True)+'\nactual '+json.dumps(actual,sort_keys=True))
`
	// The repository's development image provides PyYAML with system Python.
	command := exec.Command("/usr/bin/python3", "-c", program, path)
	command.Stdin = strings.NewReader(workerviewSchemaDocument)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("interface comparison: %v\n%s", err, output)
	}
}
