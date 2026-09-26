-- Exact service-approved connector admission grants. Old project databases
-- are rejected before this migration; only new databases receive it in v2.
CREATE TABLE plugin_enablement_managed_adapters (
    plugin_id         TEXT NOT NULL REFERENCES plugin_enablements(plugin_id) ON DELETE CASCADE,
    adapter_id        TEXT NOT NULL,
    adapter_version   TEXT NOT NULL,
    subject_namespace TEXT NOT NULL,
    PRIMARY KEY (plugin_id, adapter_id, adapter_version, subject_namespace)
) STRICT;
