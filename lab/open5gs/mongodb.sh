#!/bin/bash
set -euo pipefail

# All interfaces, so that the UDR, the PCF, the WebUI and mcp reach it from their containers.
mongod --config /etc/mongod.conf --bind_ip_all &
for _ in $(seq 30); do
  mongosh --quiet --eval 'db.runCommand({ ping: 1 })' >/dev/null 2>&1 && break
  sleep 1
done
# The WebUI login (admin / 1423) that the official installer creates, then the
# test subscribers. The database is on tmpfs, so this runs on every start.
mongosh --quiet open5gs /usr/local/share/open5gs/mongo-init.js
mongosh --quiet open5gs /usr/local/share/open5gs/test-subscribers.js

echo "MongoDB is up"
# The container stops when mongod exits.
wait
