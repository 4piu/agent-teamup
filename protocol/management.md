# Manager/core management-info v1

`teamup-core __management info` writes one JSON object and exits without
opening a project, room, or native session. It is a package-management probe,
not a public user command. Unknown required fields and unsupported protocol
versions fail closed; there is no legacy fallback.

```json
{"protocol_version":1,"component":"core","version":"1.2.3","commit":"abc","build_time":"2026-09-24T00:00:00Z","min_manager_protocol":1,"plugin_protocol":1}
```

The manager bounds execution time and output length before interpreting the
object. `min_manager_protocol` expresses the minimum management protocol the
candidate requires. `plugin_protocol` is the selected core's plugin runtime
protocol, which the manager checks against the candidate manifest's range.
Package replacement also checks project quiescence under the lifecycle lock.
A future incompatible seam must use a new protocol version.

`teamup-core __management check-plugin-unreferenced <plugin-id>` performs a
read-only check against the selected project's enabled plugin references.
It exits successfully only when replacement of that plugin ID is safe. The
manager executes the exact pinned core with the project root as its working
directory; it does not inspect the room database itself.
