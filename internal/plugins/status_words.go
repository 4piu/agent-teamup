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
			words += ", " + ServiceAvailabilityWords(status.ServiceAvailability)
		}
		return words
	default:
		return "Enabled · Stopped"
	}
}

// PluginStoppedAfterProblem reports whether human status should include a failure note.
func PluginStoppedAfterProblem(status PluginStatus) bool {
	return status.ComponentKind != ComponentClient &&
		status.Enabled && status.RuntimeState != RuntimeRunning &&
		status.RuntimeReason != "stop_unconfirmed" &&
		(status.LastFailure != "" || status.RuntimeReason != "")
}

// ServiceAvailabilityWords formats the availability shown in human status output.
func ServiceAvailabilityWords(availability ServiceAvailability) string {
	switch availability {
	case ServiceAvailabilityAwaitingHealth:
		return "starting"
	case ServiceAvailabilityNotReady:
		return "not ready"
	case ServiceAvailabilityOffline:
		return "offline"
	case ServiceAvailabilityStale:
		return "not answering"
	case ServiceAvailabilityReady:
		return "ready"
	default:
		return "status unknown"
	}
}
