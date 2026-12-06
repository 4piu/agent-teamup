package plugins

import (
	"runtime"
	"strings"
)

func filterBootstrapEnvironment(environment []string, allowed map[string]struct{}) []string {
	result := make([]string, 0, len(allowed)+1)
	for _, value := range environment {
		name, _, present := strings.Cut(value, "=")
		if !present {
			continue
		}
		if runtime.GOOS == "windows" {
			name = strings.ToUpper(name)
			switch name {
			case "APPDATA", "COMSPEC", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PATHEXT", "PROGRAMDATA",
				"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "SYSTEMDRIVE", "SYSTEMROOT",
				"TEMP", "TMP", "USERDOMAIN", "USERNAME", "USERPROFILE", "WINDIR":
				result = append(result, value)
				continue
			}
		}
		if _, accepted := allowed[name]; accepted {
			result = append(result, value)
		}
	}
	return result
}
