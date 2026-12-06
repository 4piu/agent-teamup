#!/usr/bin/env bash

set -euo pipefail
export LC_ALL=C

usage() {
  cat >&2 <<'EOF'
Usage: scripts/generate-base-notices.sh OUTPUT

Generate the deterministic third-party notice inventory for packages linked
into ./cmd/teamup and ./cmd/teamup-core. OUTPUT is atomically replaced. The script does not generate
or select Teamup's own project license.
EOF
}

fail() {
  printf 'generate-base-notices: %s\n' "$*" >&2
  exit 1
}

[[ $# -eq 1 ]] || {
  usage
  exit 2
}

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
output=$1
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

declared_go=$(awk '$1 == "go" { print "go" $2; exit }' "$repo_dir/go.mod")
notice_go=$(tr -d '\r\n' <"$repo_dir/third_party/go/VERSION")
[[ -n $declared_go && $notice_go == "$declared_go" ]] ||
  fail "third_party/go/VERSION is $notice_go; go.mod requires $declared_go"
[[ -s $repo_dir/third_party/go/LICENSE ]] || fail "Go license snapshot is missing"
unicode_emoji_version=$(awk '/^# Version: / { print $3; exit }' "$repo_dir/third_party/unicode/emoji-test.txt")
[[ -n $unicode_emoji_version ]] || fail "third_party/unicode/emoji-test.txt has no version header"
[[ -s $repo_dir/third_party/unicode/LICENSE ]] || fail "Unicode license snapshot is missing"

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/teamup-notices.XXXXXXXX")
temporary_output=$(mktemp "$output_dir/.teamup-notices.XXXXXXXX")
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
  cd -- "$repo_dir"
  while read -r platform; do
    [[ -n $platform && $platform != \#* ]] || continue
    CGO_ENABLED=0 GOOS="${platform%_*}" GOARCH="${platform#*_}" GOWORK=off go list -deps \
      -f '{{with .Module}}{{if and (not .Main) .Path}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}' \
      ./cmd/teamup ./cmd/teamup-core || exit
  done <"$repo_dir/scripts/platforms.txt"
) | awk 'NF' | sort -u >"$module_list"
[[ -s $module_list ]] || fail "linked module inventory is empty"

{
  cat <<'EOF'
TEAMUP THIRD-PARTY SOFTWARE NOTICES

This file is generated from the Go packages linked into the Teamup base
executable. It contains third-party terms only and does not license Teamup
itself. Regenerate it with scripts/generate-base-notices.sh after dependency or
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

  printf '\n===============================================================================\n'
  printf 'Component: Unicode emoji data (emoji-test.txt)\n'
  printf 'Version: Emoji %s\n' "$unicode_emoji_version"
  printf 'Source: https://www.unicode.org/Public/%s.0/emoji/emoji-test.txt\n' "$unicode_emoji_version"
  printf 'License file: LICENSE\n'
  printf '%s\n' '-------------------------------------------------------------------------------'
  cat "$repo_dir/third_party/unicode/LICENSE"
  printf '\n'

  while IFS='|' read -r module version directory; do
    [[ -n $module && -n $version && -d $directory ]] ||
      fail "invalid linked module record: $module|$version|$directory"
    mapfile -d '' license_files < <(
      find "$directory" -maxdepth 1 -type f \
        \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) \
        -print0 | sort -z
    )
    if ((${#license_files[@]} == 0)) && [[ $module@$version == github.com/mattn/go-localereader@v0.0.1 ]]; then
      # The tagged module README declares MIT. Its standalone text is pinned
      # from upstream commit 2491eb6c1c75720122ef321ed7acc3a8d9de95b1.
      license_files=("$repo_dir/third_party/go-localereader/LICENSE")
    fi
    ((${#license_files[@]} > 0)) || fail "linked module has no root license/notice file: $module@$version"
    for license_file in "${license_files[@]}"; do
      [[ -s $license_file ]] || fail "empty license file: $license_file"
      printf '\n===============================================================================\n'
      printf 'Component: %s\n' "$module"
      printf 'Version: %s\n' "$version"
      printf 'License file: %s\n' "$(basename -- "$license_file")"
      printf '%s\n' '-------------------------------------------------------------------------------'
      cat "$license_file"
      printf '\n'
    done
  done <"$module_list"
} >"$temporary_output"

chmod 0644 "$temporary_output"
mv -f -- "$temporary_output" "$output"
temporary_output=
trap - EXIT HUP INT TERM
cleanup
