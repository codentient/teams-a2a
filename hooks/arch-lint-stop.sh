#!/usr/bin/env bash
set -euo pipefail

input=$(cat)
if [[ "$input" =~ \"stop_hook_active\"[[:space:]]*:[[:space:]]*true ]]; then
  exit 0
fi

repo_root=$(git rev-parse --show-toplevel)
set +e
output=$(bash "$repo_root/hooks/arch-lint.sh" 2>&1)
status=$?
set -e

if [[ $status -eq 0 ]]; then
  exit 0
fi

if [[ -n "$output" ]]; then
  printf '%s\n' "$output" >&2
fi
printf '%s\n' '{"decision":"block","reason":"Architecture lint failed. Fix the reported Go dependency violations and rerun."}'
