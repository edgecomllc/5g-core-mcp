#!/bin/bash
# Adds the 20 test subscribers defined in open5gs/test-subscribers.js, replacing earlier copies of them.
# "remove" deletes them. Other subscribers are left alone.
set -euo pipefail
cd "$(dirname "$0")/.."

mode="${1:-add}"
case "$mode" in
  add | remove) ;;
  *)
    echo "Usage: $0 [add|remove]" >&2
    exit 1
    ;;
esac

docker compose exec -T -e MODE="$mode" mongodb mongosh --quiet open5gs /dev/stdin < open5gs/test-subscribers.js
