#!/usr/bin/env bash
# Prints the services that the changed files on stdin affect, one per line. A
# service is affected by its apps (demo/<service>, demo/<service>-frontend);
# every service by the workflows that build them. With --all it prints every
# service.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

all="$(for f in demo/*/Dockerfile; do basename "$(dirname "$f")"; done | grep -v -- '-frontend$')"
if [ "${1:-}" = --all ]; then
  echo "$all"
  exit
fi

while read -r file; do
  case "$file" in
    .github/workflows/service.yaml | .github/workflows/services.yaml | \
      .github/scripts/affected-services.sh)
      echo "$all" ;;
    demo/*/*)
      app="${file#demo/}"
      app="${app%%/*}"
      echo "${app%-frontend}" ;;
  esac
done | { grep -Fx -f <(echo "$all") || true; } | sort -u
