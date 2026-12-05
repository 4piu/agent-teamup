#!/usr/bin/env bash
# Rebuild the Web UI shipping files and private maps with the release toolchain.
set -euo pipefail

repo_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
webui_dir=$repo_dir/plugins/webui
scratch=$(mktemp -d "$webui_dir/.sourcemaps-build-XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT

# Stage the build separately from the checkout's dependencies and outputs.
docker run --rm --init --user "$(id -u):$(id -g)" -e HOME=/tmp \
  -v "$webui_dir:/source:ro" -v "$scratch:/repo/plugins/webui" \
  -w /repo/plugins/webui node:22.23.2 bash -e -o pipefail -c '
    actual_node=$(node --version)
    actual_npm=$(npm --version)
    if [[ $actual_node != v22.23.2 || $actual_npm != 10.9.8 ]]; then
      printf "build-webui-assets: requires Node v22.23.2/npm 10.9.8; found Node %s/npm %s\n" \
        "$actual_node" "$actual_npm" >&2
      exit 1
    fi
    tar --exclude=node_modules -C /source -cf - \
      .gitignore package.json package-lock.json tsconfig.json vite.config.ts frontend | tar -xf -
    npm ci
    npm run build
  '

for output in assets sourcemaps; do
  rm -rf -- "$webui_dir/$output"
  mv -- "$scratch/$output" "$webui_dir/$output"
done
