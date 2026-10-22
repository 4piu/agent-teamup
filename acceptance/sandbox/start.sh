#!/usr/bin/env bash
# Start the copied room for <run-dir> (after setup.sh) inside the sandbox: project from the copy, candidate core and
# bundles, scratch paths in the copy's plugin enablement, fixture-only session manager, Web UI on the scratch port.
# Rehearsed 2026-10-20 on main a7ce1e9a (see README.md).
set -euo pipefail
run=${1:?run dir}
port=${PORT:-4392}
[[ $port != 4179 ]] || { echo "refusing the live port" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
ns() { "$here/ns.sh" "$run" "$@"; }
project=$run/proj
teamup_dir=$project/.teamup
mkdir -p "$project"
cd "$project"
ns teamup init "$project" >/dev/null
command cp -f "$run/copy/project.json" "$teamup_dir/project.json"
mkdir -p "$teamup_dir/data" && chmod 700 "$teamup_dir/data"
command cp -f "$run/copy/room.sqlite3" "$teamup_dir/data/room.sqlite3" && chmod 600 "$teamup_dir/data/room.sqlite3"
command cp -a "$run/copy/attachments" "$teamup_dir/data/attachments"
# The live config with restore off: nothing is restarted from the copy's last state.
python3 - "$teamup_dir/config.json" <<'EOF'
import json, sys
config = json.load(open("/home/foo/Documents/Project/agent-teamup/.teamup/config.json"))
config["agents_after_server_restart"] = "off"
config["on_demand"] = False
open(sys.argv[1], "w").write(json.dumps(config, separators=(",", ":")))
EOF
chmod 600 "$teamup_dir/config.json"
# Inside the sandbox only: the copy's room ID names an abstract socket the live server also uses on the host.
ns teamup install "$run/bin/teamup-core"
ns teamup install "$run/bundles/webui"
ns teamup install "$run/bundles/session-manager"
webui_config=$teamup_dir/plugin-config/teamup.webui/active
manager_config=$teamup_dir/plugin-config/teamup.session-manager/active
mkdir -p "$webui_config" "$manager_config" && chmod 700 "$teamup_dir/plugin-config" "$teamup_dir"/plugin-config/* "$webui_config" "$manager_config"
printf '{"port":%d}\n' "$port" > "$webui_config/listen.json"
for file in avatars.json sidebar-order.json project.json; do
  [[ -f $run/copy/webui-$file ]] && command cp -f "$run/copy/webui-$file" "$webui_config/$file"
done
python3 - "$manager_config/session-manager.json" "$run" <<'EOF'
import json, sys
path, run = sys.argv[1], sys.argv[2]
profile = {"adapter": "codex-app-server", "supported_version": "0.153.4", "codex_binary": f"{run}/bin/codex",
           "teamup_binary": f"{run}/bin/teamup", "model": "fixture-model", "reasoning_effort": "low",
           "sandbox": "danger-full-access", "approval_policy": "never"}
open(path, "w").write(json.dumps({"format_version": 1, "profiles": {"default": profile}}))
EOF
# MANAGER_COPY=1: start the manager on a copy of the live manager store (taken by setup-time VACUUM INTO into
# $run/copy/manager.sqlite3). The sandbox must then isolate PIDs (UNSHARE_PID=1), since the store names live processes.
if [[ ${MANAGER_COPY:-} == 1 ]]; then
  [[ ${UNSHARE_PID:-} == 1 ]] || { echo "MANAGER_COPY needs UNSHARE_PID=1" >&2; exit 1; }
  command cp -f "$run/copy/manager.sqlite3" "$manager_config/session-manager.sqlite3"
fi
chmod 600 "$webui_config"/* "$manager_config"/*
# The copy's enablement row names the live config dir and bundle manifest: point both at the scratch project.
manifest=$(ls -d "$teamup_dir"/plugins/teamup.session-manager/0.1.0-dev/*/manifest.json | head -1)
sqlite3 "$teamup_dir/data/room.sqlite3" "UPDATE plugin_enablements SET config_path='$manager_config', approved_registration_path='$manifest' WHERE plugin_id='teamup.session-manager';"
[[ $(sqlite3 "$teamup_dir/data/room.sqlite3" "SELECT count(*) FROM plugin_enablements WHERE config_path LIKE '/home/foo/Documents/Project/agent-teamup/%' OR approved_registration_path LIKE '/home/foo/Documents/Project/agent-teamup/%';") == 0 ]] \
  || { echo "copy still names live plugin paths" >&2; exit 1; }
ns teamup server up -d >/dev/null
for _ in $(seq 30); do ns teamup plugin status 2>/dev/null | grep -q 'teamup.session-manager.*runtime=running' && break; sleep 1; done
ns teamup plugin status | tee "$run/evidence/plugin-status.txt"
setsid "$here/ns.sh" "$run" teamup webui > "$run/webui.out" 2>&1 < /dev/null &
for _ in $(seq 30); do [[ -s $run/launch-url ]] && break; sleep 1; done
cat "$run/launch-url"
# Isolation check: the host can't reach the scratch Web UI.
if curl -s -m 2 -o /dev/null "http://127.0.0.1:$port/"; then echo "scratch port reachable from the host" >&2; exit 1; fi
echo "started; host cannot reach 127.0.0.1:$port"
