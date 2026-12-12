package plugins

// PluginStateWords describes the plugin's enablement and runtime state.
// A non-empty webAddress means the local Web UI server is running.
func PluginStateWords(status PluginStatus, webAddress string) string {
	switch {
	case status.RuntimeReason == "stop_unconfirmed":
		return "Stopping — the old process isn't confirmed gone, so nothing was started"
	case status.ComponentKind == ComponentClient:
		if status.PluginID != "teamup.webui" {
			return "Started from the terminal"
		}
		if webAddress != "" {
			return "Running at " + webAddress
		}
		return "Stopped"
	case !status.Enabled:
		return "Disabled"
	case status.RuntimeState == RuntimeRunning:
		words := "Enabled · Running"
		if status.ServiceAvailability != "" && status.ServiceAvailability != ServiceAvailabilityReady {
			words += ", " + string(status.ServiceAvailability)
		}
		return words
	default:
		words := "Enabled · Stopped"
		if status.LastFailure != "" {
			words += " (" + status.LastFailure + ")"
		}
		if status.RuntimeReason != "" {
			words += " — " + status.RuntimeReason
		}
		return words
	}
}
