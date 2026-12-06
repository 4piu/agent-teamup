#!/usr/bin/env bash

set -euo pipefail
export LC_ALL=C

usage() {
  cat >&2 <<'EOF'
Usage: scripts/generate-plugin-notices.sh PLUGIN OUTPUT

Generate the deterministic third-party notice inventory for one first-party
plugin. PLUGIN must be webui or session-manager. OUTPUT is
atomically replaced. Web UI generation requires the committed npm lockfile's
packages to be installed already; generation never accesses the network.
EOF
}

fail() {
  printf 'generate-plugin-notices: %s\n' "$*" >&2
  exit 1
}

[[ $# -eq 2 ]] || {
  usage
  exit 2
}

plugin=$1
case "$plugin" in
  webui)
    executable=teamup-webui
    ;;
  session-manager)
    executable=teamup-session-manager
    ;;
  *)
    fail "unsupported plugin: $plugin"
    ;;
esac

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
plugin_dir=$repo_dir/plugins/$plugin
output=$2
if [[ $output != /* ]]; then
  output=$PWD/$output
fi
output_dir=$(dirname -- "$output")
[[ -d $output_dir ]] || fail "output directory does not exist: $output_dir"
[[ ! -L $output ]] || fail "refusing symbolic-link output: $output"
[[ ! -e $output || -f $output ]] || fail "refusing non-regular output: $output"

for command_name in awk basename cat chmod find go mktemp mv rm sort tr; do
  command -v "$command_name" >/dev/null 2>&1 || fail "required command not found: $command_name"
done

declared_go=$(awk '$1 == "go" { print $2; exit }' "$plugin_dir/go.mod")
[[ $declared_go =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] ||
  fail "invalid Go version in plugins/$plugin/go.mod: $declared_go"
if [[ $declared_go =~ ^[0-9]+\.[0-9]+$ ]]; then
  declared_go=$declared_go.0
fi
notice_go=$(tr -d '\r\n' <"$repo_dir/third_party/go/VERSION")
[[ $notice_go == "go$declared_go" ]] ||
  fail "third_party/go/VERSION is $notice_go; plugins/$plugin/go.mod requires go$declared_go"
[[ -s $repo_dir/third_party/go/LICENSE ]] || fail "Go license snapshot is missing"

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/teamup-plugin-notices.XXXXXXXX")
temporary_output=$(mktemp "$output_dir/.teamup-plugin-notices.XXXXXXXX")
cleanup() {
  [[ -z ${work_dir:-} ]] || rm -rf -- "$work_dir"
  [[ -z ${temporary_output:-} ]] || rm -f -- "$temporary_output"
}
abort() {
  trap - EXIT HUP INT TERM
  cleanup
  exit 130
}
trap cleanup EXIT
trap abort HUP INT TERM

module_list=$work_dir/modules
(
  cd -- "$plugin_dir"
  while read -r platform; do
    [[ -n $platform && $platform != \#* ]] || continue
    CGO_ENABLED=0 GOOS="${platform%_*}" GOARCH="${platform#*_}" GOWORK=off go list -deps \
      -f '{{with .Module}}{{if and (not .Main) .Path}}{{.Path}}|{{.Version}}|{{.Dir}}|{{with .Replace}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}{{end}}' \
      "./cmd/$executable" || exit
  done <"$repo_dir/scripts/platforms.txt"
) | awk 'NF' | sort -u >"$module_list"

npm_list=$work_dir/npm-packages
: >"$npm_list"
if [[ $plugin == webui ]]; then
  command -v node >/dev/null 2>&1 || fail "required command not found: node"
  [[ -s $plugin_dir/package-lock.json ]] || fail "Web UI package-lock.json is missing"
  [[ -s $plugin_dir/node_modules/.package-lock.json ]] ||
    fail "Web UI dependencies are not installed from the committed lockfile"
  node - "$plugin_dir" "$npm_list" <<'NODE'
const fs = require("fs");
const path = require("path");

const pluginDir = process.argv[2];
const output = process.argv[3];
const lock = JSON.parse(fs.readFileSync(path.join(pluginDir, "package-lock.json"), "utf8"));
const installedLock = JSON.parse(fs.readFileSync(path.join(pluginDir, "node_modules", ".package-lock.json"), "utf8"));
if (lock.lockfileVersion !== 3 || installedLock.lockfileVersion !== 3) {
  throw new Error("Web UI notice generation requires npm lockfileVersion 3");
}
if (!lock.packages || !installedLock.packages) {
  throw new Error("Web UI lockfile has no packages map");
}

// A package the plugin declares only as a development dependency is a build tool, even when a runtime package lists it as an optional peer
// (npm then marks it `devOptional`); it is not embedded in the browser assets.
const manifest = JSON.parse(fs.readFileSync(path.join(pluginDir, "package.json"), "utf8"));
const buildOnly = new Set(Object.keys(manifest.devDependencies || {}).filter((name) => !(manifest.dependencies || {})[name]));
const records = [];
for (const [packagePath, locked] of Object.entries(lock.packages)) {
  if (!packagePath.startsWith("node_modules/") || locked.dev === true || buildOnly.has(packagePath.slice("node_modules/".length))) continue;
  const installed = installedLock.packages[packagePath];
  if (!installed || installed.version !== locked.version) {
    throw new Error(`${packagePath}@${locked.version} is not installed from the committed lockfile`);
  }
  const packageFile = path.join(pluginDir, packagePath, "package.json");
  const metadata = JSON.parse(fs.readFileSync(packageFile, "utf8"));
  if (!metadata.name || metadata.name.includes("|") || metadata.name.includes("\n")) {
    throw new Error(`invalid installed package name at ${packagePath}`);
  }
  if (metadata.version !== locked.version) {
    throw new Error(`${metadata.name} installed version ${metadata.version} does not match lockfile ${locked.version}`);
  }
  records.push(`${metadata.name}|${locked.version}|${packagePath}`);
}
records.sort();
if (records.length === 0) throw new Error("Web UI production dependency inventory is empty");
fs.writeFileSync(output, `${records.join("\n")}\n`, { encoding: "utf8", mode: 0o600 });
NODE
fi

{
  cat <<EOF
TEAMUP $plugin PLUGIN THIRD-PARTY SOFTWARE NOTICES

This file is generated from the Go packages linked into the $executable
executable$(if [[ $plugin == webui ]]; then printf ' and the production npm dependency closure embedded in its browser assets'; fi).
It contains third-party terms only and does not license Teamup itself.
Regenerate it with scripts/generate-plugin-notices.sh after dependency or
Go-version changes.
EOF

  printf '\n===============================================================================\n'
  printf 'Component: Go standard library and runtime\n'
  printf 'Version: %s\n' "$notice_go"
  printf 'Source: https://github.com/golang/go/tree/%s\n' "$notice_go"
  printf 'License file: LICENSE\n'
  printf '%s\n' '-------------------------------------------------------------------------------'
  cat "$repo_dir/third_party/go/LICENSE"
  printf '\n'

  while IFS='|' read -r module version directory replacement_path replacement_version replacement_directory; do
    [[ -n $module && -n $version && -d $directory ]] ||
      fail "invalid linked module record: $module|$version|$directory"
    # The session manager reuses this repository's owned connector utilities.
    # That exact local module is first-party source, not a patched external
    # dependency. All other replacements keep the confinement rule below.
    if [[ $module == github.com/4piu/agent-teamup && $replacement_directory == "$repo_dir" && -z $replacement_version ]]; then
      continue
    fi
    local_replacement=
    if [[ -n $replacement_path ]]; then
      [[ -n $replacement_directory && -d $replacement_directory ]] ||
        fail "invalid replacement for linked module: $module@$version"
      if [[ -z $replacement_version ]]; then
        case "$replacement_directory" in
          "$plugin_dir"/*)
            local_replacement=${replacement_directory#"$plugin_dir"/}
            ;;
          *)
            fail "local replacement escapes plugin directory: $module@$version"
            ;;
        esac
        [[ -s $replacement_directory/PATCHES.md ]] ||
          fail "local replacement has no PATCHES.md provenance: $module@$version"
      fi
    fi
    mapfile -d '' license_files < <(
      find "$directory" -maxdepth 1 -type f \
        \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) \
        -print0 | sort -z
    )
    ((${#license_files[@]} > 0)) || fail "linked module has no root license/notice file: $module@$version"
    for license_file in "${license_files[@]}"; do
      [[ -s $license_file ]] || fail "empty license file: $license_file"
      printf '\n===============================================================================\n'
      printf 'Component: %s\n' "$module"
      printf 'Version: %s\n' "$version"
      if [[ -n $local_replacement ]]; then
        printf 'Local replacement: %s\n' "$local_replacement"
      elif [[ -n $replacement_path ]]; then
        printf 'Replacement: %s@%s\n' "$replacement_path" "$replacement_version"
      fi
      printf 'License file: %s\n' "$(basename -- "$license_file")"
      printf '%s\n' '-------------------------------------------------------------------------------'
      cat "$license_file"
      printf '\n'
    done
    if [[ -n $local_replacement ]]; then
      printf '\n===============================================================================\n'
      printf 'Component: %s\n' "$module"
      printf 'Version: %s\n' "$version"
      printf 'Local replacement: %s\n' "$local_replacement"
      printf 'Patch record: PATCHES.md\n'
      printf '%s\n' '-------------------------------------------------------------------------------'
      cat "$replacement_directory/PATCHES.md"
      printf '\n'
    fi
  done <"$module_list"

  while IFS='|' read -r package version package_path; do
    [[ -n $package && -n $version && $package_path == node_modules/* ]] ||
      fail "invalid npm package record: $package|$version|$package_path"
    package_directory=$plugin_dir/$package_path
    [[ -d $package_directory ]] || fail "installed npm package is missing: $package@$version"
    mapfile -d '' license_files < <(
      find "$package_directory" -maxdepth 1 -type f \
        \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) \
        -print0 | sort -z
    )
    ((${#license_files[@]} > 0)) || fail "production npm package has no root license/notice file: $package@$version"
    for license_file in "${license_files[@]}"; do
      [[ -s $license_file ]] || fail "empty license file: $license_file"
      printf '\n===============================================================================\n'
      printf 'Component: npm:%s\n' "$package"
      printf 'Version: %s\n' "$version"
      printf 'License file: %s\n' "$(basename -- "$license_file")"
      printf '%s\n' '-------------------------------------------------------------------------------'
      cat "$license_file"
      printf '\n'
    done
  done <"$npm_list"
  if [[ $plugin == webui ]]; then
    # Code copied into the source tree, and a build-time stylesheet compiled into the assets: neither is in the production closure.
    tw_license=$plugin_dir/node_modules/tw-animate-css/LICENSE
    [[ -s $repo_dir/third_party/webui/shadcn-ui-LICENSE && -s $tw_license ]] || fail "shadcn/ui or tw-animate-css license is missing"
    printf '\n===============================================================================\n'
    printf 'Component: shadcn/ui parts (copied into frontend/src/components/ui and frontend/src/shadcn-variants.css)\n'
    printf 'License file: third_party/webui/shadcn-ui-LICENSE\n'
    printf '%s\n' '-------------------------------------------------------------------------------'
    cat "$repo_dir/third_party/webui/shadcn-ui-LICENSE"
    printf '\n===============================================================================\n'
    printf 'Component: npm:tw-animate-css (animation utilities compiled into the stylesheet)\n'
    printf 'License file: LICENSE\n'
    printf '%s\n' '-------------------------------------------------------------------------------'
    cat "$tw_license"
    printf '\n'
  fi
} >"$temporary_output"

chmod 0644 "$temporary_output"
mv -f -- "$temporary_output" "$output"
temporary_output=
trap - EXIT HUP INT TERM
cleanup
