#!/bin/sh
set -eu

# Interfaces inherit rp_filter from the host. Packets that XDP passes to the kernel carry a UE
# source address on ran while their route points out of core, so strict mode would drop them.
for conf in all ran core; do
  sysctl -w "net.ipv4.conf.$conf.rp_filter=0" >/dev/null
done
# N6: decapsulated UE packets leave through the NAT container instead of Docker's gateway.
ip route replace default via 10.2.0.1 dev core

exec sh /app/bin/entrypoint.sh --config /etc/eupf/config.yml
