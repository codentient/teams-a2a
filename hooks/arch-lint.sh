#!/usr/bin/env bash
set -euo pipefail

repo_root=$(git rev-parse --show-toplevel)
cd "$repo_root"

changed_go_files=$(
  {
    git diff --name-only HEAD -- ':(glob)**/*.go'
    git ls-files --others --exclude-standard -- ':(glob)**/*.go'
  }
)
if [[ -z "$changed_go_files" ]]; then
  exit 0
fi

if go version >/dev/null 2>&1; then
  exec make arch-lint
fi

if command -v mise >/dev/null 2>&1; then
  go_version=$(awk '$1 == "go" { print $2; exit }' go.mod)
  exec mise x "go@$go_version" -- make arch-lint
fi

exec make arch-lint
