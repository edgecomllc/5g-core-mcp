#!/usr/bin/env bash
set -euo pipefail

revision=${1:?pass Git commit SHA}
image=${2:?pass Docker image name}
docker build --platform linux/amd64 \
  --build-arg "MCP_GIT_SHA=$revision" -t "$image" open5gs-mcp
container=$(docker run -d -e MCP_TOKEN=ci-smoke-token -e MCP_VERSION=v1 -e PROBE_SOCKET=/unused/probe.sock \
  -p 127.0.0.1::8765 "$image")
trap 'docker rm -f "$container" >/dev/null 2>&1 || true' EXIT
address=$(docker port "$container" 8765/tcp)
for attempt in {1..30}; do
  code=$(curl --max-time 2 -s -o /dev/null -w '%{http_code}' "http://$address/v1/mcp" || true)
  if [[ "$code" == 401 ]]; then
    unversioned=$(curl --max-time 2 -s -o /dev/null -w '%{http_code}' "http://$address/mcp" || true)
    [[ "$unversioned" == 404 ]]
    exit 0
  fi
  sleep 1
done
docker logs "$container"
exit 1
