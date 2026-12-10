#!/usr/bin/env bash
set -euo pipefail

image=${1:?pass GHCR image by digest}
revision=${2:?pass Git SHA from the release workflow}
port=${3:?pass host port, one free port per version}
version=${4:?pass API version such as v1}
[[ $EUID == 0 ]]
[[ $image =~ ^ghcr\.io/edgecomllc/niit-2571-mcp@sha256:[0-9a-f]{64}$ ]]
[[ $revision =~ ^[0-9a-f]{40}$ ]]
[[ $port =~ ^[0-9]{1,5}$ && 10#$port -ge 1024 && 10#$port -le 65535 ]]
[[ $version =~ ^v[1-9][0-9]*$ ]]
[[ -s /etc/niit2571-mcp/probe.env && -s /etc/niit2571-mcp/mcp.env ]]
script_dir=$(cd -- "$(dirname -- "$0")" && pwd)
group_id=$(getent group niit-mcp | cut -d: -f3)
[[ -n $group_id ]]

install -d -m 0700 /etc/niit2571-mcp
exec 9>/etc/niit2571-mcp/deploy.lock
flock -n 9

docker pull "$image"
image_revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")
if [[ $image_revision != "$revision" ]]; then
  printf 'Unexpected image revision: %s\n' "$image_revision" >&2
  exit 1
fi

export MCP_IMAGE="$image" MCP_PROBE_GID="$group_id" MCP_HOST_PORT="$port" MCP_VERSION="$version"
project="niit2571-mcp-$version"
docker compose -p "$project" -f "$script_dir/compose.yaml" config -q

tmp=$(mktemp -d)
container=''
cleanup() {
  if [[ -n $container ]]; then
    docker rm "$container" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

container=$(docker create "$image")
docker cp "$container:/open5gs-mcp" "$tmp/open5gs-mcp"
install -m 0755 "$tmp/open5gs-mcp" "/usr/local/sbin/niit2571-mcp-probe.$revision"
ln -sfn "niit2571-mcp-probe.$revision" /usr/local/sbin/niit2571-mcp-probe

install -m 0644 "$script_dir/niit2571-mcp-probe.service" /etc/systemd/system/niit2571-mcp-probe.service
systemctl daemon-reload
systemctl enable niit2571-mcp-probe.service
systemctl restart niit2571-mcp-probe.service

ready=false
for attempt in {1..10}; do
  if curl -fsS --max-time 3 --unix-socket /var/lib/niit2571-mcp/probe.sock \
    http://localhost/v1/status -o /dev/null; then
    ready=true
    break
  fi
  sleep 1
done
[[ $ready == true ]]

docker compose -p "$project" -f "$script_dir/compose.yaml" up -d --no-deps --no-build --pull never --force-recreate mcp

ready=false
for attempt in {1..15}; do
  code=$(curl --max-time 2 -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/$version/mcp" || true)
  if [[ $code == 401 ]]; then
    ready=true
    break
  fi
  sleep 1
done
[[ $ready == true ]]

printf 'MCP_IMAGE=%s\nMCP_PROBE_GID=%s\nMCP_HOST_PORT=%s\nMCP_VERSION=%s\nMCP_GIT_SHA=%s\n' \
  "$image" "$group_id" "$port" "$version" "$revision" > "$tmp/release.env"
install -d -m 0700 /etc/niit2571-mcp/releases
release_tmp=$(mktemp /etc/niit2571-mcp/releases/.release.XXXXXX)
install -m 0600 "$tmp/release.env" "$release_tmp"
mv -f -- "$release_tmp" "/etc/niit2571-mcp/releases/$version.env"
docker compose -p "$project" -f "$script_dir/compose.yaml" ps mcp
