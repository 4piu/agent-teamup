package cli

import (
	"errors"
	"path/filepath"
	"slices"
)

// ManagedConnectorProject returns the explicit project anchor for a managed
// connector invocation. Both the executable pin check and command dispatch use
// this parser so that neither discovers a managed project from the worker cwd.
func ManagedConnectorProject(args []string) (root string, managed bool, err error) {
	if len(args) < 4 || args[0] != "connector" || args[2] != "mcp" || !slices.Contains(args[3:], "--managed") {
		return "", false, nil
	}
	switch args[1] {
	case "claude", "codex", "opencode", "copilot", "antigravity":
	default:
		return "", false, nil
	}
	invalid := errors.New("Managed connectors need --project <absolute project root>.")
	seenManaged, seenProject := false, false
	for i := 3; i < len(args); i++ {
		switch args[i] {
		case "--managed":
			if seenManaged {
				return "", true, invalid
			}
			seenManaged = true
		case "--project":
			if seenProject || i+1 == len(args) {
				return "", true, invalid
			}
			i++
			root, seenProject = args[i], true
		default:
			return "", true, errors.New("Unknown managed connector argument: " + args[i])
		}
	}
	if !filepath.IsAbs(root) {
		return "", true, invalid
	}
	return root, true, nil
}
