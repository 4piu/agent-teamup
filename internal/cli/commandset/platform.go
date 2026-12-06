package commandset

import "runtime"

const WindowsConnectorRefusal = "Teamup's connectors don't run on Windows in this version."

func RefuseConnector(args []string) bool {
	return runtime.GOOS == "windows" && len(args) > 0 && args[0] == "connector"
}
