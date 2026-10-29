package plugins

// HostAdapter is one managed_adapters entry of a running manifest, in manifest order.
type HostAdapter struct {
	AdapterID        string
	AdapterVersion   string
	SubjectNamespace string
}

// HostInfo describes a pinned service whose manifest declares managed_adapters.
type HostInfo struct {
	ServiceID   string
	PluginID    string
	DisplayName string
	Adapters    []HostAdapter
}

type HostDirectory interface {
	HostBySession(sessionID string) (HostInfo, bool)
	Host(serviceID string) (HostInfo, bool)
	ConnectedHosts() []HostInfo
}

var _ HostDirectory = (*Host)(nil)

// These projections share the repository lock with pin replacement and service
// session transitions. A newly selected registration is never consulted.
func (host *Host) HostBySession(sessionID string) (HostInfo, bool) {
	repository := host.repository
	repository.mu.Lock()
	defer repository.mu.Unlock()
	var pluginID, serviceID string
	err := repository.store.DB().QueryRow(`SELECT e.plugin_id, s.service_id
FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.session_id = ? AND s.server_instance_id = ? AND s.status = 'active'
  AND s.expires_at_us > ? AND e.enabled = 1 AND e.revision = s.enablement_revision`,
		sessionID, repository.serverInstanceID, repository.now().UTC().UnixMicro()).Scan(&pluginID, &serviceID)
	if err != nil {
		return HostInfo{}, false
	}
	return host.infoLocked(pluginID, serviceID)
}

func (host *Host) Host(serviceID string) (HostInfo, bool) {
	repository := host.repository
	repository.mu.Lock()
	defer repository.mu.Unlock()
	var pluginID string
	if err := repository.store.DB().QueryRow(`SELECT plugin_id FROM plugin_enablements WHERE service_id = ?`, serviceID).Scan(&pluginID); err != nil {
		return HostInfo{}, false
	}
	return host.infoLocked(pluginID, serviceID)
}

func (host *Host) ConnectedHosts() []HostInfo {
	repository := host.repository
	repository.mu.Lock()
	defer repository.mu.Unlock()
	items := []HostInfo{}
	rows, err := repository.store.DB().Query(`SELECT e.plugin_id, s.service_id
FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.server_instance_id = ? AND s.status = 'active' AND s.expires_at_us > ?
  AND e.enabled = 1 AND e.revision = s.enablement_revision ORDER BY s.service_id`,
		repository.serverInstanceID, repository.now().UTC().UnixMicro())
	if err != nil {
		return items
	}
	defer rows.Close()
	for rows.Next() {
		var pluginID, serviceID string
		if err := rows.Scan(&pluginID, &serviceID); err != nil {
			return []HostInfo{}
		}
		if info, ok := host.infoLocked(pluginID, serviceID); ok {
			items = append(items, info)
		}
	}
	if rows.Err() != nil {
		return []HostInfo{}
	}
	return items
}

func (host *Host) infoLocked(pluginID, serviceID string) (HostInfo, bool) {
	pin, ok := host.repository.servicePins[pluginID]
	if !ok || len(pin.manifest.ManagedAdapters) == 0 {
		return HostInfo{}, false
	}
	info := HostInfo{ServiceID: serviceID, PluginID: pluginID, DisplayName: pin.manifest.DisplayName,
		Adapters: make([]HostAdapter, len(pin.manifest.ManagedAdapters))}
	for i, adapter := range pin.manifest.ManagedAdapters {
		info.Adapters[i] = HostAdapter{AdapterID: adapter.AdapterID, AdapterVersion: adapter.AdapterVersion, SubjectNamespace: adapter.SubjectNamespace}
	}
	return info, true
}
