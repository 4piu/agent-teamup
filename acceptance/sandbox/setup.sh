#!/usr/bin/env bash
# UI-rework acceptance (checkpoint plan dev-notes eb2554c, step 3): build a candidate commit and start it against a
# read-only copy of the live room, isolated in its own user+network namespace.
#
# Usage: setup.sh <candidate-commit> <run-dir>
# Then:  ns.sh <run-dir> <command...>   runs a command inside the same namespace (browser, CLI, probes).
#
# Isolation:
# - the live room is only read: sqlite3 .backup through a mode=ro connection, plus a copy of attachments;
# - the copy runs in a new network namespace, so its abstract core socket (named after the room ID) and its ports
#   can't collide with or reach the live room's, and nothing can reach a model provider;
# - HOME, CODEX_HOME and XDG dirs point into the run dir; the live session-manager state, Claude state, trusted
#   clients and listen port are never copied;
# - the session manager starts with no bindings; AS-3 uses one fixture Codex worker (no model).
set -euo pipefail

candidate=${1:?candidate commit}
run=${2:?run dir}
port=${PORT:-4392}
repo=/home/foo/Documents/Project/agent-teamup
live=$repo/.teamup
[[ $port != 4179 ]] || { echo "refusing the live port" >&2; exit 1; }
[[ ! -e $run ]] || { echo "run dir exists: $run" >&2; exit 1; }
mkdir -p "$run"/{bin,home,codex-home,bundles/webui,bundles/session-manager,evidence}
src=$run/src
git -C "$repo" worktree add -q --detach "$src" "$candidate"
git -C "$src" rev-parse HEAD > "$run/evidence/candidate.txt"

export GOWORK=off GOTOOLCHAIN=local
(cd "$src" && go build -o "$run/bin/teamup" ./cmd/teamup && go build -o "$run/bin/teamup-core" ./cmd/teamup-core)
(cd "$src/plugins/webui" && go build -o "$run/bundles/webui/teamup-webui" ./cmd/teamup-webui)
command cp -f "$src/plugins/webui/manifest.json" "$src/plugins/webui/THIRD_PARTY_NOTICES.txt" "$run/bundles/webui/"
(cd "$src/plugins/session-manager" && go build -o "$run/bundles/session-manager/teamup-session-manager" ./cmd/teamup-session-manager)
command cp -f "$src/plugins/session-manager/manifest.json" "$src/plugins/session-manager/THIRD_PARTY_NOTICES.txt" "$run/bundles/session-manager/"
(cd "$src/conformance/fixture-codex-app-server" && go build -o "$run/bin/codex" .)
printf '#!/bin/sh\nprintf "%%s\\n" "$1" > %q\n' "$run/launch-url" > "$run/bin/xdg-open"
chmod 700 "$run/bin/xdg-open"

# Read-only snapshot of the live room (consistent, WAL included). Sizes are recorded for the report.
started=$(date -u +%FT%TZ)
mkdir -p "$run/copy" && chmod 700 "$run/copy"
# VACUUM INTO reads one consistent snapshot; .backup restarts on every live write and never finishes on a busy room.
sqlite3 "file:$live/data/room.sqlite3?mode=ro" "VACUUM INTO '$run/copy/room.sqlite3'"
chmod 600 "$run/copy/room.sqlite3"
[[ $(sqlite3 "$run/copy/room.sqlite3" "PRAGMA integrity_check;") == ok ]] || { echo "copy integrity check failed" >&2; exit 1; }
# The live room is one migration behind the candidate, and production refuses older formats by design: migrate the
# copy by hand with the candidate's own storage package (no RequireCurrentFormat), then confirm a production open.
mkdir -p "$src/cmd/accmigrate"
cat > "$src/cmd/accmigrate/main.go" <<'GO'
package main

import (
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/storage"
)

func main() {
	store, err := storage.OpenWithOptions(os.Args[1], os.Args[2], storage.Options{})
	if err != nil { fmt.Fprintln(os.Stderr, "migrate:", err); os.Exit(1) }
	store.Close()
	store, err = storage.Open(os.Args[1], os.Args[2])
	if err != nil { fmt.Fprintln(os.Stderr, "production open:", err); os.Exit(1) }
	store.Close()
	fmt.Println("migrated and production-open ok")
}
GO
room_id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["project_id"])' "$live/project.json")
(cd "$src" && go run ./cmd/accmigrate "$room_id" "$run/copy/room.sqlite3") > "$run/evidence/migration.txt" 2>&1 || { cat "$run/evidence/migration.txt" >&2; exit 1; }
sqlite3 "$run/copy/room.sqlite3" "SELECT migration_number, migration_name FROM schema_migrations ORDER BY migration_number DESC LIMIT 2;" >> "$run/evidence/migration.txt"
find "$run/copy" -maxdepth 2 >> "$run/evidence/migration.txt"
command cp -a "$live/data/attachments" "$run/copy/attachments"
# Manager copy (S6 opens a real worker's conversation): a read-only snapshot of the live manager store, upgraded by
# hand from 18 to the candidate's 19 with the candidate's own upgradeV19 text, then validated with store.Open.
# start.sh needs MANAGER_COPY=1 and UNSHARE_PID=1, because this store names live worker PIDs.
manager_live=$live/plugin-config/teamup.session-manager/active/session-manager.sqlite3
date -u +%FT%TZ > "$run/evidence/manager-snapshot-at.txt"
sqlite3 "file:$manager_live?mode=ro" "VACUUM INTO '$run/copy/manager.sqlite3'"
chmod 600 "$run/copy/manager.sqlite3"
store_dir=$src/plugins/session-manager/internal/store
cat > "$store_dir/zz_acc_test.go" <<'GO'
package store

import (
	"context"
	"fmt"
	"os"
	"testing"
)

func TestAccPrintUpgradeV19(t *testing.T) {
	if out := os.Getenv("ACC_SQL_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(upgradeV19), 0o600); err != nil { t.Fatal(err) }
	}
}

func TestAccOpenCopy(t *testing.T) {
	path, project := os.Getenv("ACC_MANAGER_DB"), os.Getenv("ACC_PROJECT")
	if path == "" { t.Skip() }
	store, err := Open(context.Background(), path, project)
	if err != nil { t.Fatal(err) }
	fmt.Println("manager copy opens at the candidate schema")
	store.Close()
}
GO
(cd "$src/plugins/session-manager" && ACC_SQL_OUT=$run/copy/upgrade-v19.sql go test -count=1 -run TestAccPrintUpgradeV19 ./internal/store/ >/dev/null)
manager_version=$(sqlite3 "$run/copy/manager.sqlite3" "PRAGMA user_version")
if [[ $manager_version == 18 ]]; then
  { echo "BEGIN IMMEDIATE;"; cat "$run/copy/upgrade-v19.sql"; echo ";"; echo "PRAGMA user_version=19;"; echo "COMMIT;"; } | sqlite3 "$run/copy/manager.sqlite3"
elif [[ $manager_version != 19 ]]; then echo "manager copy is at $manager_version, expected 18 or 19" >&2; exit 1; fi
(cd "$src/plugins/session-manager" && ACC_MANAGER_DB=$run/copy/manager.sqlite3 ACC_PROJECT=$room_id go test -count=1 -v -run TestAccOpenCopy ./internal/store/) >> "$run/evidence/migration.txt" 2>&1 \
  || { echo "manager copy does not open" >&2; tail -20 "$run/evidence/migration.txt" >&2; exit 1; }

command cp -f "$live/project.json" "$run/copy/project.json"
for file in avatars.json sidebar-order.json project.json; do
  [[ -f $live/plugin-config/teamup.webui/active/$file ]] && command cp -f "$live/plugin-config/teamup.webui/active/$file" "$run/copy/webui-$file"
done
{ echo "snapshot_started=$started"; du -sb "$run/copy/room.sqlite3" "$run/copy/attachments";
  sqlite3 "$run/copy/room.sqlite3" "SELECT 'messages', count(*) FROM messages; SELECT 'members', count(*) FROM members; SELECT 'service_commands', count(*) FROM plugin_service_commands; SELECT 'schema_migrations', count(*) FROM schema_migrations;"
} > "$run/evidence/snapshot.txt" 2>&1
chmod 700 "$run/codex-home"  # the fixture Codex app server requires a 0700 state dir
printf '{"version":1}\n' > "$run/codex-home/scenario.json" && chmod 600 "$run/codex-home/scenario.json"
echo "prepared $run for $(cat "$run/evidence/candidate.txt")"
