package manager

import (
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"strings"
)

func bindingEnvironment(environment []string, bindingID string) []string {
	result := make([]string, 0, len(environment)+1)
	prefix := processfacts.BindingEnvironment + "="
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	if bindingID != "" {
		result = append(result, prefix+bindingID)
	}
	return result
}
