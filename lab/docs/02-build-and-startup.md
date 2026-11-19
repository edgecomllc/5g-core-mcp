# How the lab is built and started

This page walks through every file that defines the lab, in the order things happen. It starts with the rules that keep the lab reproducible and with `docker-compose.yml`, then goes through each container: how its image is built, what its configuration means, and what its start script does. It ends with the order of events during `docker compose up`.

For the 5G terms used here, see [5G basics](01-5g-basics.md).

## The ground rules

Three rules make every container start from the same state:

1. **Everything is decided at build time.** Each image starts from a base image pinned by digest. It installs pinned software versions and has its configs and start script copied in. Nothing is downloaded, installed or patched when a container starts, and nothing is mounted from the host. If you edit a file in this repository, the change reaches the containers only after a rebuild.
2. **Run-time state lives in memory.** The subscriber database, the core's logs and UERANSIM's process list are on tmpfs mounts. eUPF mounts its own bpf filesystem inside its container. All of this disappears when a container stops.
3. **Nothing is pre-provisioned.** The core starts with an empty subscriber database. The only record is the WebUI's admin account, which the official Open5GS installer also creates.

As a result, both `docker compose restart` and `docker compose down` followed by `docker compose up` bring back the state of a fresh install.

## docker-compose.yml

### Project name and networks

```yaml
name: 5g
...
networks:
  ran_net:
    ipam:
      config:
        - subnet: 10.1.0.0/24
          gateway: 10.1.0.254
  core_net:
    ipam:
      config:
        - subnet: 10.2.0.0/24
          gateway: 10.2.0.254
```

`name: 5g` fixes the project name, so the networks are always called `5g_ran_net` and `5g_core_net`, whatever the directory is called.

The two bridge networks stand for two sites: the radio site (`ran_net`) and the operator's core site (`core_net`). On each bridge, Docker's own gateway (the host) is moved to `.254`, so that `.1` is free for the `nat` container, which plays the router between the sites. The host keeps an address on both bridges, so you can reach any container address from the host (see [Developing against the lab](04-development.md)).

Only `nat` and `eupf` are on both networks. The gNB cannot reach the core directly, so its signalling goes through `nat`, like a base station's traffic crossing a transport network.

| Container | ran_net | core_net |
|---|---|---|
| `nat` | 10.1.0.1 (`ran`) | 10.2.0.1 (`core`) |
| `ueransim` | 10.1.0.2 (`ran`) | |
| `eupf` | 10.1.0.3 (`ran`) | 10.2.0.3 (`core`) |
| `smf` | | 10.2.0.4 (`core`) |
| `amf` | | 10.2.0.5 (`core`) |
| `nrf`, `ausf`, `udm`, `pcf`, `nssf`, `bsf` | | 10.2.0.10 to 10.2.0.15, in this order (`core`) |
| `udr` | | 10.2.0.20 (`core`) |
| `mongodb` | | 10.2.0.30 (`core`) |
| `webui` | | 10.2.0.31 (`core`) |
| `mcp` (optional) | | 10.2.0.32 (`core`) |
| `scp` | | 10.2.0.200 (`core`) |

The network functions keep the last number of their address in a default Open5GS install, where the NRF is 127.0.0.10, for example (see [Configuration: open5gs/config/](#configuration-open5gsconfig)).

### Settings shared by several services

- `interface_name`: each container names its network interface after the network: `ran` on `ran_net`, `core` on `core_net`. Without it Docker names them `eth0` and `eth1` in no guaranteed order, and eUPF's config and start script need to know which interface is which.
- `init: true`: Docker runs a small init process as PID 1, which forwards stop signals to the start script. A shell script running as PID 1 ignores SIGTERM, so without it every stop waits 10 seconds and then kills the container. `eupf`, the network functions and `mcp` do not need it, because their main process is a program that handles SIGTERM itself.
- `image:` next to `build:` gives each built image a readable name with the upstream version, for example `5g/eupf:0.7.2`.

### nat

```yaml
    cap_add:
      - NET_ADMIN
    sysctls:
      net.ipv4.ip_forward: "1"
    networks:
      ...
      core_net:
        ipv4_address: 10.2.0.1
        interface_name: core
        # The default route, so UE traffic to the internet leaves through core.
        gw_priority: 1
```

`NET_ADMIN` lets the start script change iptables rules and routes inside the container. `ip_forward` makes the kernel forward packets between interfaces, which is what a router does. A container on two networks gets its default route from one of them, and `gw_priority` makes that `core_net` (Docker's gateway 10.2.0.254). Traffic from the UEs therefore leaves through the same network on every machine.

### eupf

```yaml
    privileged: true
    sysctls:
      net.ipv4.ip_forward: "1"
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:8080/api/v1/pfcp_associations | grep -q 10.2.0.4"]
      interval: 5m
      start_period: 60s
      start_interval: 1s
```

The eUPF project's own instructions run its container with four added capabilities (`NET_ADMIN`, `SYS_RESOURCE`, `BPF`, `PERFMON`) and the host's `/sys/fs/bpf` mounted in. That way eBPF maps pinned there survive an eUPF restart and forwarding carries on. This lab wants the opposite, a restart with no leftover sessions. So eUPF mounts a private bpf filesystem inside its container, and its start script changes per-interface sysctls. Mounting needs `SYS_ADMIN` and an exception from Docker's AppArmor profile, and writing sysctls needs a writable `/proc/sys`. `privileged` provides all of that.

`ip_forward` is needed even though XDP forwards most packets itself. The kernel route lookup that eUPF's XDP program uses reports "forwarding disabled" when it is off. The packet then falls back to the kernel, which cannot forward it either.

The healthcheck asks eUPF's REST API for its PFCP associations. The container counts as healthy once the SMF (10.2.0.4) has associated, which is the point where the core can create sessions. During startup it checks every second. Once healthy, it checks every 5 minutes, because eUPF logs every API request.

### The network functions

```yaml
x-nf: &nf
  tmpfs:
    - /var/log/open5gs
  healthcheck:
    test: ["CMD", "/healthcheck.sh"]
    start_period: 60s
    start_interval: 1s
...
  amf:
    <<: *nf
    build:
      context: ./open5gs
      target: nf
      args:
        NF: amf
    image: 5g/open5gs-amf:2.8.0
    container_name: amf
    depends_on:
      scp:
        condition: service_healthy
```

Each of the ten Open5GS network functions has a service of its own, named after the function: `nrf`, `scp`, `ausf`, `udm`, `udr`, `pcf`, `nssf`, `bsf`, `amf` and `smf`. They need no extra privileges: they only open sockets.

- `x-nf` holds the settings they share. Compose ignores top-level keys that start with `x-`, and `<<: *nf` copies the block into each service.
- `build` builds the `nf` stage of `open5gs/Dockerfile` with the function's name as the build argument `NF` (see [open5gs](#open5gs)).
- The tmpfs mount holds the Open5GS log files, which are empty at every start.
- The healthcheck passes once the NRF lists the function as registered. During startup it checks every second.
- `depends_on` with `condition: service_healthy` orders the start: the NRF first, then the SCP, then the rest, because every function registers with the NRF through the SCP. Open5GS functions retry until that works, so the order mainly keeps errors out of the logs and makes `--wait` mean that the core is ready. The UDR and the PCF also wait for `mongodb`, and the SMF starts after eUPF, so that its first PFCP association request finds eUPF listening.

### mongodb

```yaml
    init: true
    tmpfs:
      - /var/lib/mongodb
      - /var/log/mongodb
    healthcheck:
      test: ["CMD", "mongosh", "--quiet", "open5gs", "--eval", "quit(db.accounts.countDocuments() ? 0 : 1)"]
      interval: 5m
      start_period: 60s
      start_interval: 1s
```

- The two tmpfs mounts hold MongoDB's data and its log, so the subscriber database is empty at every start.
- `init: true`, because the container's main process is a shell script.
- The healthcheck passes once the WebUI's account is in the database, which the start script adds right after MongoDB comes up. Each check starts `mongosh`, which takes about a second of CPU, so once healthy it only checks every 5 minutes.

### webui

```yaml
    init: true
    depends_on:
      mongodb:
        condition: service_healthy
    environment:
      DB_URI: mongodb://10.2.0.30/open5gs
    ports:
      - "127.0.0.1:9999:9999"
    healthcheck:
      test: ["CMD", "curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:9999"]
      start_period: 60s
      start_interval: 1s
```

- `init: true`, because Node.js ignores SIGTERM when it is a container's main process.
- `DB_URI` tells the WebUI where its database is. It starts once `mongodb` is healthy, so its login exists.
- The WebUI listens on port 9999 and is published on the host's `localhost` only, because it uses a default password.
- The healthcheck passes once the WebUI answers.

### ueransim

```yaml
    cap_add:
      - NET_ADMIN
    devices:
      - /dev/net/tun:/dev/net/tun
    tmpfs:
      - /tmp
```

`nr-ue` creates a TUN interface for each PDU session and adds routing rules for it, which needs `NET_ADMIN` and the TUN device. UERANSIM keeps a file per running gNB and UE in `/tmp/UERANSIM.proc-table/`, which `nr-cli` uses to find them. On tmpfs, those files cannot outlive a restart.

### mcp

```yaml
    profiles:
      - mcp
    depends_on:
      - mongodb
    environment:
      MONGODB_URI: mongodb://10.2.0.30/open5gs
      MCP_TOKEN: ${MCP_TOKEN:-}
    healthcheck:
      test: ["CMD", "python", "-c", "import socket; socket.create_connection(('127.0.0.1', 8000), 2)"]
      start_period: 30s
      start_interval: 1s
    ports:
      - "8000:8000"
```

- `profiles`: Compose only starts the service when the `mcp` profile is active, for example through `COMPOSE_PROFILES=mcp` in `.env`. Without it, the lab is the containers above. [mcp/README.md](../mcp/README.md) describes the setup.
- `MCP_TOKEN: ${MCP_TOKEN:-}`: Compose fills in the token from the shell or from `.env`, or leaves it empty. The server refuses to start without one.
- `MONGODB_URI` points at the `mongodb` container.
- The healthcheck only opens a TCP connection. The server opens its port once it is ready, so `--wait` returns when it accepts requests, and the check leaves no line in the access log.
- Port 8000 is published on all of the host's addresses, unlike the WebUI, so that Cursor on another machine can connect. The token protects it.

## nat

### Build: nat/Dockerfile

```dockerfile
FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends iptables iproute2 \
    && rm -rf /var/lib/apt/lists/*
COPY start.sh /start.sh
CMD ["/bin/bash", "/start.sh"]
```

1. The base image is Ubuntu 24.04, pinned by digest. A tag like `ubuntu:24.04` moves whenever Ubuntu publishes an update, but a digest always names the same bytes. `nat`, the images in `open5gs/` and `ueransim` all use this same digest.
2. `iptables` provides the NAT rules and `iproute2` the `ip` command. `--no-install-recommends` keeps optional extras out, and deleting the apt lists keeps the image small.
3. The start script is copied in and run with bash.

### Start: nat/start.sh

```bash
iptables -t nat -A PREROUTING -d 10.1.0.1 -p sctp --dport 38412 -j DNAT --to-destination 10.2.0.5
```

**N2 forwarding.** The gNB is configured with only one AMF address, 10.1.0.1:38412, which is this container. This rule rewrites the destination of those SCTP packets to the real AMF, 10.2.0.5, as they arrive (DNAT, destination NAT). The kernel then routes them out of `core`.

```bash
iptables -t nat -A POSTROUTING -d 10.2.0.5 -p sctp -j MASQUERADE
```

**Return path for N2.** The AMF would answer the gNB's address, 10.1.0.2, through its default gateway, the Docker host. The host does not forward between the two lab networks, so the replies would be lost. This rule rewrites the source of the forwarded packets to this container's own address (10.2.0.1), so the AMF answers here. Linux connection tracking remembers both rewrites and reverses them on the replies, so the gNB sees answers coming from 10.1.0.1, the address it connected to. The AMF sees the gNB as 10.2.0.1, which shows up in its log as `gNB-N2 accepted[10.2.0.1]`.

```bash
ip route replace 10.45.0.0/16 via 10.2.0.3
```

**N6, downlink.** 10.45.0.0/16 is the pool the SMF hands UE addresses from. Replies from the internet to a UE address must go to eUPF (10.2.0.3), which tunnels them to the gNB.

```bash
iptables -t nat -A POSTROUTING -s 10.45.0.0/16 -j MASQUERADE
```

**N6, uplink.** UE packets arrive from eUPF with their UE source address, for example 10.45.0.2. Nothing outside the lab knows that range, and Docker's NAT on the host only translates the bridge subnets. This rule hides the UE addresses behind 10.2.0.1. The host then translates 10.2.0.1 into its own address on the way out, as it does for any container.

```bash
exec sleep infinity
```

The rules live in the container's network namespace, which exists only while a process runs in it. `sleep` keeps it alive, and `exec` replaces the shell so the init process can stop `sleep` directly.

The script never adds a FORWARD rule because a new network namespace starts with an empty firewall that accepts forwarded traffic.

## eupf

### Build: eupf/Dockerfile

```dockerfile
FROM ghcr.io/edgecomllc/eupf:0.7.2@sha256:01ad44889ce546ae0720cdc9e648889e9a653d40a20a1867d6751ae6cbb6cb08
ENV GIN_MODE=release
COPY config.yml /etc/eupf/config.yml
COPY start.sh /start.sh
ENTRYPOINT ["/bin/sh", "/start.sh"]
```

1. The base is the eUPF project's own image for release 0.7.2, pinned by digest. It is Alpine Linux with the eUPF binary at `/app/bin/eupf` and a small entrypoint script at `/app/bin/entrypoint.sh`.
2. `GIN_MODE=release` puts the REST API's web framework (Gin) in release mode, which drops its debug banner and its route listing at startup.
3. The config and the start script are copied in. The image's own entrypoint is replaced with the start script, which calls the original entrypoint at the end.

The image is not rebuilt from eUPF's source. The pinned digest already fixes every byte of it.

### Configuration: eupf/config.yml

```yaml
interface_name: [ran, core]
```

The interfaces to attach the XDP program to. GTP-U from the gNB (N3) arrives on `ran`. Packets for UEs arrive from the NAT (N6) on `core`. The same program handles both directions and tells them apart by looking at each packet.

```yaml
xdp_attach_mode: generic
```

Generic XDP runs in the kernel's common receive path and works on any interface, including Docker's veth pairs. Native mode would run inside a network driver and is the choice on real hardware. Generic is also eUPF's default; it is written out because the choice matters.

```yaml
pfcp_address: :8805
pfcp_node_id: 10.2.0.3
```

PFCP (N4) listens on port 8805 on all addresses. The default, 127.0.0.1:8805, is not reachable from the SMF in another container. The node ID is how eUPF identifies itself in PFCP messages, and it must be an address the SMF can reach. It matches the UPF address in `smf.yaml`.

```yaml
n3_address: 10.1.0.3
```

The address the gNB sends uplink GTP-U to. It has to be on `ran_net`, because that is the only network the gNB is on.

```yaml
feature_ftup: true
```

FTUP (F-TEID allocation by the UP function) means the UPF, not the SMF, picks the tunnel ID and address for the uplink tunnel. eUPF then hands out its N3 address, 10.1.0.3. Without FTUP, the SMF picks them and uses the address it knows eUPF by, the PFCP address 10.2.0.3. The gNB cannot reach that address, so the UE would register and get an IP address but no packet would get through.

Settings left at their defaults include the REST API on port 8080, Prometheus metrics on port 9090, `logging_level: info`, and room for 65535 sessions. `GET /api/v1/config` on the REST API shows the full effective configuration.

### Start: eupf/start.sh

```sh
for conf in all ran core; do
  sysctl -w "net.ipv4.conf.$conf.rp_filter=0" >/dev/null
done
```

**Reverse-path filtering off.** With `rp_filter` on, the kernel drops a packet if the route back to its source does not go out of the interface the packet came in on. eUPF's XDP program forwards most packets itself. When it cannot (for example, before it knows the NAT's MAC address), it hands the packet to the kernel already decapsulated. That packet has a UE source address and arrived on `ran`, but the route back to the UE points out of `core`, so strict filtering drops it. Each interface inherits its value from the host (Ubuntu uses 2, "loose", and some distributions use 1, "strict"). The kernel applies the higher of `all` and the interface's own value, so the script sets all three.

```sh
ip route replace default via 10.2.0.1 dev core
```

**N6 next hop.** Decapsulated UE packets are routed by destination, for example to 142.250.x.x. Docker's default gateway would send them to the host, which neither translates UE addresses nor knows how to route replies back to them. With the NAT container as the default gateway, `nat` plays the role of the data network's router. eUPF's own traffic (PFCP, GTP-U, its API) stays on the directly connected subnets and is not affected.

```sh
exec sh /app/bin/entrypoint.sh --config /etc/eupf/config.yml
```

The upstream entrypoint mounts a bpf filesystem at `/sys/fs/bpf` and debugfs at `/sys/kernel/debug` when they are missing, and then replaces itself with `/app/bin/eupf`. Nothing is mounted from the host, so these mounts are new and empty at every start, and so are the eBPF maps that eUPF pins there. The entrypoint is started with `sh` because the image does not mark it executable.

eUPF then:

1. reads the config and sizes its eBPF maps from the session limit;
2. loads its eBPF programs and attaches the XDP program to `ran` and `core`;
3. starts the PFCP server on :8805, the REST API on :8080 and metrics on :9090;
4. waits for the SMF's PFCP Association Setup Request.

In `docker compose logs eupf` this looks like:

```
INF Attached XDP program to iface "ran" (index 3)
INF Attached XDP program to iface "core" (index 2)
INF Starting PFCP connection: :8805 with Node ID: 10.2.0.3, N3 address: 10.1.0.3, N9 address: 127.0.0.1
INF running on :8080
INF running on :9090
INF Got Association Setup Request from: 10.2.0.4
INF Saving new association: &{ID:10.2.0.4 ...
```

The interface index numbers can differ between runs. The N9 address is for chaining UPFs, which this lab does not do. Each request to the REST API or the metrics endpoint adds a `[GIN]` line to this log, including the healthcheck's.

## open5gs

`open5gs/` builds every image that comes from the Open5GS release: one per network function, `mongodb` and `webui`. They share one Dockerfile, whose stages build the common parts once.

### Build: open5gs/Dockerfile

The Dockerfile repeats what Open5GS's installation guide does on a fresh Ubuntu machine, with every download pinned, and splits the result into images.

**Version pins.** All pins are `ARG`s at the top of the file, so one place shows what the images contain. Each stage repeats the names of the ones it uses (`ARG MONGODB_VERSION`), because an `ARG` above the first `FROM` is not visible inside a stage otherwise.

| ARG | Value | Pins |
|---|---|---|
| `OPEN5GS_DEB_VERSION` | `2.8.0~noble5` | The Open5GS packages from the PPA |
| `OPEN5GS_VERSION`, `OPEN5GS_SRC_SHA256` | `2.8.0`, `a04d66f6...` | The release source tarball, for the WebUI, `open5gs-dbctl` and `mongo-init.js` |
| `OPEN5GS_PPA_KEY` | `CA542085...` | Fingerprint of the PPA's signing key |
| `MONGODB_VERSION`, `MONGOSH_VERSION` | `8.0.34`, `2.14.0` | MongoDB server and shell |
| `MONGODB_KEY` | `4B0752C1...` | Fingerprint of MongoDB's signing key |
| `NODE_VERSION`, `NODE_SHA256` | `20.20.2`, `df770b2a...` | Node.js for the WebUI |

**Stage `base`: package sources.**

```dockerfile
FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852 AS base
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg xz-utils iproute2 procps \
    && curl -fsSL "https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x${OPEN5GS_PPA_KEY}" \
        | gpg --dearmor -o /usr/share/keyrings/open5gs.gpg \
    ...
    && gpg --show-keys --with-colons /usr/share/keyrings/open5gs.gpg \
        | awk -F: '$1 == "fpr" { print $10 }' | grep -qx "${OPEN5GS_PPA_KEY}" \
    ...
```

1. Install the tools the build needs (`curl`, `gnupg`, `xz-utils`) and two for debugging inside the containers (`ip` from `iproute2`, `ps` from `procps`). `curl` also serves the healthchecks.
2. Download the signing keys of the Open5GS PPA (from Ubuntu's keyserver) and of MongoDB's repository, and convert them to the binary format apt reads.
3. Check that each key's fingerprint is the pinned one. If a key is ever replaced, the build fails instead of trusting it.
4. Add the two package sources, each restricted to its own key (`signed-by`). This is the same as Open5GS's `add-apt-repository ppa:open5gs/latest` step, without installing add-apt-repository itself.

Every other stage starts from `base` and installs only what its image needs.

**Stage `source`: the release tarball.**

```dockerfile
RUN curl -fsSL -o /tmp/open5gs.tar.gz "https://github.com/open5gs/open5gs/archive/refs/tags/v${OPEN5GS_VERSION}.tar.gz" \
    && echo "${OPEN5GS_SRC_SHA256}  /tmp/open5gs.tar.gz" | sha256sum -c - \
    && mkdir /src \
    && tar -xzf /tmp/open5gs.tar.gz -C /src --strip-components=1 \
```

The source of the same release, checked against its SHA-256 and unpacked to `/src`. No image is built from this stage. `mongodb` and `webui` copy files out of it.

**Stage `nf`: one network function.**

```dockerfile
FROM base AS nf
RUN apt-get update \
    && apt-get install -y --no-install-recommends "open5gs=${OPEN5GS_DEB_VERSION}" \
    && rm -rf /var/lib/apt/lists/*
COPY --chmod=755 healthcheck.sh /healthcheck.sh
ARG NF
ENV NF=${NF}
COPY config/${NF}.yaml /etc/open5gs/${NF}.yaml
CMD exec "open5gs-${NF}d" -c "/etc/open5gs/${NF}.yaml"
```

- `open5gs` is a meta-package that depends on every Open5GS package at exactly the same version, so this one pin fixes all of them. The packages install the NF programs (`/usr/bin/open5gs-amfd`, `open5gs-smfd`, ...), one default config per NF in `/etc/open5gs/`, the `/var/log/open5gs` directory and systemd units, which stay unused because a container runs no systemd.
- `docker-compose.yml` builds this stage once per network function, with the build argument `NF` set to its name, for example `amf`, and tags the result `5g/open5gs-amf:2.8.0`. Everything above `ARG NF` is the same for all of them, so Docker builds those layers once and the ten images share them. The images differ only in the last layers: the function's config and its name in the `NF` variable.
- Each image therefore contains every NF program and the package's default configs, but replaces only its own function's config and runs only that function.
- `CMD` in shell form expands `${NF}` when the container starts. `exec` then replaces the shell with the NF program, which becomes the container's main process and handles SIGTERM itself, so a stop takes a fraction of a second without an init process.

**Stage `mongodb`.**

```dockerfile
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        "mongodb-org-server=${MONGODB_VERSION}" \
        "mongodb-mongosh=${MONGOSH_VERSION}" \
    ...
COPY --from=source --chmod=644 /src/docs/assets/webui/mongo-init.js /usr/local/share/open5gs/mongo-init.js
COPY --from=source --chmod=755 /src/misc/db/open5gs-dbctl /usr/local/bin/open5gs-dbctl
COPY mongodb.sh /mongodb.sh
```

Open5GS only needs MongoDB's server and shell, not the full `mongodb-org` set. They bring `mongod`, its config `/etc/mongod.conf` and `mongosh`. From the release come `mongo-init.js`, which creates the WebUI login, and `open5gs-dbctl`, the command-line tool for subscribers. The tool runs `mongosh` against `localhost`, so it lives in this image.

**Stage `webui`.**

```dockerfile
RUN curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz" \
    && echo "${NODE_SHA256}  /tmp/node.tar.xz" | sha256sum -c - \
    && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner \
    ...
COPY --from=source /src/webui /tmp/webui
RUN cd /tmp/webui \
    && npm clean-install \
    && npm run build \
    && mkdir -p /usr/lib/node_modules \
    && mv /tmp/webui /usr/lib/node_modules/open5gs \
    ...
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=9999
CMD ["node", "server/index.js"]
```

1. The official Node.js build, checked against the SHA-256 that nodejs.org publishes and unpacked into `/usr/local`, which puts `node` and `npm` on the PATH. This build is for x86-64 only.
2. The WebUI, built the way Open5GS's official WebUI installer (`https://open5gs.org/open5gs/assets/webui/install`) builds it: `npm clean-install` and `npm run build` in the release's `webui/`, then a move to `/usr/lib/node_modules/open5gs`. The build skips source files below a `node_modules` directory, which is why it cannot run in place. The installer also registers a systemd service and runs `mongo-init.js`. Here the `mongodb` container runs `mongo-init.js`, and the tarball's checksum is checked, where the installer fetches whatever is at the URL.
3. The environment of the installer's systemd service. It is set after the build, because with `NODE_ENV=production` npm would leave out the development packages the build needs. `NEXT_TELEMETRY_DISABLED=1`, set earlier, stops Next.js, the WebUI's framework, from sending anonymous usage data during the build.

`npm clean-install` installs exactly the dependency versions recorded in the release's `package-lock.json` and checks their hashes, so the WebUI's dependencies are pinned too. npm warns about outdated packages with known vulnerabilities. That is the state of the upstream WebUI, and one reason the port is published on localhost only.

### Configuration: open5gs/config/

One file per network function, which replaces the package's file of the same name in that function's image. Each is the package's default with the commented-out examples removed and its loopback addresses moved to `core_net`. A fresh install runs all functions on one machine, each on its own 127.0.0.x address. Here each runs in its own container on 10.2.0.x, with the same last number:

| NF | Container address | Package default |
|---|---|---|
| SMF | 10.2.0.4 | 127.0.0.4 |
| AMF | 10.2.0.5 | 127.0.0.5 |
| NRF | 10.2.0.10 | 127.0.0.10 |
| AUSF | 10.2.0.11 | 127.0.0.11 |
| UDM | 10.2.0.12 | 127.0.0.12 |
| PCF | 10.2.0.13 | 127.0.0.13 |
| NSSF | 10.2.0.14 | 127.0.0.14 |
| BSF | 10.2.0.15 | 127.0.0.15 |
| UDR | 10.2.0.20 | 127.0.0.20 |
| SCP | 10.2.0.200 | 127.0.0.200 |

Every function's REST server (`sbi.server`) listens on its address, port 7777. As a client, each sends all requests through the SCP at 10.2.0.200:7777, and the SCP asks the NRF at 10.2.0.10:7777. The UDR and the PCF read subscriber data from `db_uri`, `mongodb://10.2.0.30/open5gs`, where the package default is `localhost`. Apart from these addresses, the files are exactly what a fresh install contains. The other values worth knowing:

**amf.yaml**

- `ngap`: the NGAP server on 10.2.0.5:38412, which the gNB reaches through the NAT container.
- `metrics`: Prometheus metrics on 10.2.0.5:9090.
- `guami`: the AMF's globally unique identity, made of the PLMN (999/70) and an AMF ID (region 2, set 1).
- `tai`: the tracking areas this AMF serves, PLMN 999/70 with TAC 1. The gNB must announce the same.
- `plmn_support`: the PLMN and its slices, here SST 1. The gNB's and the UE's slices must be among them.
- `security`: algorithm preference. Integrity: NIA2, then NIA1, then NIA0 (none). Ciphering: NEA0 (none) first, so NAS messages stay readable in captures.
- `network_name`, `amf_name`: names sent to the UE, and the AMF's own name in NGAP.
- `time.t3512`: the periodic registration timer given to UEs, 540 seconds.

**smf.yaml**

```yaml
  pfcp:
    server:
      - address: 10.2.0.4
    client:
      upf:
        - address: 10.2.0.3
```

The SMF's PFCP socket is on its own address, and it associates with eUPF at 10.2.0.3. The package default for the UPF is 127.0.0.7, which is `open5gs-upfd` on the same machine. The rest of the file:

- `metrics`: Prometheus metrics on 10.2.0.4:9090.
- `gtpc`: GTP-C, used when the SMF acts as a 4G gateway. Not used here, so it stays on 127.0.0.4.
- `gtpu`: the SMF's own GTP-U socket, used only to answer IPv6 router solicitations. UERANSIM sessions here are IPv4, so it is not used either and stays on 127.0.0.4.
- `session`: the pools UE addresses come from. 10.45.0.0/16 for IPv4 (the NAT routes this range to eUPF) and 2001:db8:cafe::/48 for IPv6.
- `dns`, `mtu`: sent to the UE in the session parameters.
- `freeDiameter`: the Diameter config for 4G policy and charging interfaces. Not used here.

**The others.** `nrf.yaml` names the PLMN it serves, 999/70. `nssf.yaml` lists the NRF for slice SST 1. `udm.yaml` points to the home network keys the package ships, which the UDM uses to decrypt concealed subscriber identities (SUCI). `pcf.yaml` also serves metrics, on 10.2.0.13:9090.

### Start: the network functions

A network function's container has no start script: it runs `open5gs-<nf>d -c /etc/open5gs/<nf>.yaml` as its only process. As soon as it starts, the function registers with the NRF, and then finds the others through it. All functions except the SCP send these requests through the SCP. The SCP talks to the NRF directly. Each logs to the container's output, so `docker compose logs amf` shows only the AMF, and to `/var/log/open5gs/<nf>.log` inside its container.

The healthcheck, `open5gs/healthcheck.sh`, asks the NRF whether a function of the container's type is registered:

```sh
nrf=http://10.2.0.10:7777/nnrf-nfm/v1/nf-instances
if [ "$NF" = nrf ]; then
  exec curl -fs -o /dev/null --http2-prior-knowledge "$nrf"
fi
curl -s --http2-prior-knowledge "$nrf?nf-type=$(echo "$NF" | tr a-z A-Z)" | grep -q '"totalItemCount":[1-9]'
```

`nf-instances?nf-type=AMF` is the NRF's standard query for the registered functions of one type, and the answer counts them in `totalItemCount`. The NRF itself counts as healthy once it answers at all. The SBI is HTTP/2 without TLS, which curl only speaks with `--http2-prior-knowledge`. The NRF does not log these queries.

The milestones in the logs:

```
[nrf] INFO: [<id>] NF registered [Heartbeat:10s]     (docker compose logs nrf, once per function)
[amf] INFO: ngap_server() [10.2.0.5]:38412           (docker compose logs amf)
[smf] INFO: PFCP associated [10.2.0.3]:8805          (docker compose logs smf)
```

### Start: open5gs/mongodb.sh

```bash
mongod --config /etc/mongod.conf --bind_ip_all &
```

Starts MongoDB in the background with the package's config: data in `/var/lib/mongodb`, log in `/var/log/mongodb/mongod.log`, port 27017. Both directories are tmpfs mounts, so this is an empty database every time. The config only listens on 127.0.0.1. `--bind_ip_all` adds 10.2.0.30, where the UDR, the PCF, the WebUI and `mcp` reach it from their containers. Like in any Open5GS install, it has no access control.

```bash
for _ in $(seq 30); do
  mongosh --quiet --eval 'db.runCommand({ ping: 1 })' >/dev/null 2>&1 && break
  sleep 1
done
mongosh --quiet open5gs /usr/local/share/open5gs/mongo-init.js
```

Waits up to 30 seconds for MongoDB to answer, then runs the official `mongo-init.js`. If the `accounts` collection is empty, it inserts the WebUI login `admin` with password `1423`. This is the only record the database starts with. Subscribers are in a different collection (`subscribers`), which stays empty. If MongoDB never answers, `mongosh` fails and `set -e` stops the container.

```bash
wait
```

Waits for `mongod`. When it exits, the script and with it the container end, so a crashed database shows up as a stopped container in `docker compose ps`.

### Start: the WebUI

The `webui` container runs `node server/index.js` in `/usr/lib/node_modules/open5gs`, the way the installer's systemd service runs it. `NODE_ENV=production` serves the pre-built pages. In development mode the WebUI would rebuild them on the fly and create the admin account itself. `HOSTNAME=0.0.0.0` makes it listen on all interfaces, so the published port reaches it. `DB_URI`, set in `docker-compose.yml`, points it at the `mongodb` container instead of `localhost`. On its first start it writes random session secrets to `.env` in its directory.

## ueransim

### Build: ueransim/Dockerfile

The image is built in two stages, so the compilers stay out of the final image.

**Stage `build`.**

```dockerfile
RUN git clone --depth 1 --branch "${UERANSIM_VERSION}" https://github.com/aligungr/UERANSIM.git /src \
    && test "$(git -C /src rev-parse HEAD)" = "${UERANSIM_COMMIT}" \
    && CMAKE_BUILD_PARALLEL_LEVEL="$(nproc)" make -C /src
```

1. Install the build tools: compilers, CMake, git and the SCTP development headers.
2. Clone release tag `v3.3.0`, without history.
3. Check that the tag points at commit `6bf5a1a96aaef6ae8778b9d8b477ac6e2bbf8156`. A tag can be moved, but a commit hash names exactly one version of the source.
4. Build. UERANSIM's makefile runs CMake in release mode and copies `nr-gnb`, `nr-ue`, `nr-cli`, `nr-binder` and `libdevbnd.so` into `build/`. `CMAKE_BUILD_PARALLEL_LEVEL` lets the compile use every CPU core. The makefile does not pass `make -j` through to CMake.

**Final stage.**

```dockerfile
RUN apt-get update \
    && apt-get install -y --no-install-recommends libsctp1 iproute2 iputils-ping \
COPY --from=build /src/build/ /opt/ueransim/build/
COPY gnb.yaml ue.yaml /opt/ueransim/config/
ENV PATH=/opt/ueransim/build:$PATH
WORKDIR /opt/ueransim
CMD ["sleep", "infinity"]
```

A fresh copy of the same Ubuntu base with only what the programs need at run time:

- `libsctp1`: the SCTP library `nr-gnb` links against.
- `iproute2`: `nr-ue` runs `ip` to set up routing for its TUN interfaces.
- `iputils-ping`: for testing.

The binaries go to `/opt/ueransim/build`, which is put on the PATH, and the configs to `/opt/ueransim/config`. The container itself runs nothing. A fresh install has no gNB or UE running, and you start them yourself.

The tools:

- `nr-gnb`: the base station.
- `nr-ue`: the phone. `-n 5` simulates 5 UEs with consecutive IMSIs.
- `nr-cli`: talks to a running gNB or UE.
- `nr-binder`: runs another program with all of its sockets bound to a UE address, using `libdevbnd.so`.

### Configuration: ueransim/gnb.yaml

| Field | Value | Meaning |
|---|---|---|
| `mcc`, `mnc` | 999, 70 | The PLMN the cell broadcasts. It must be in the AMF's `plmn_support`, and the UE looks for it. |
| `nci` | `0x000000010` | The 36-bit NR cell identity. |
| `idLength` | 32 | How many leading bits of `nci` form the gNB ID. The rest identify the cell within the gNB. Here gNB ID 1, cell 0. |
| `tac` | 1 | The tracking area the cell belongs to. It must be in the AMF's `tai` list. |
| `linkIp` | 127.0.0.1 | Where the gNB listens for the simulated radio link. The UE's `gnbSearchList` points here. |
| `ngapIp` | 10.1.0.2 | The source address for the SCTP association to the AMF. |
| `gtpIp` | 10.1.0.2 | The address for GTP-U. The gNB tells the core this address during session setup, and eUPF sends downlink packets to it. |
| `amfConfigs` | 10.1.0.1:38412 | The AMF to connect to. This is the NAT container, which forwards to 10.2.0.5. |
| `slices` | SST 1 | The slices the gNB announces in NG Setup. |
| `ignoreStreamIds` | true | UERANSIM checks which SCTP stream each NGAP message arrives on, and Open5GS uses other streams than it expects for some messages. `true` turns that check off. |

NAT changes the addresses in IP headers, but not addresses carried inside NGAP messages. That is why `gtpIp` must be an address eUPF can reach directly: 10.1.0.2 on `ran_net`, where eUPF also has an interface.

### Configuration: ueransim/ue.yaml

| Field | Value | Meaning |
|---|---|---|
| `supi` | `imsi-999700000000001` | The subscriber identity. MCC 999, MNC 70, subscriber number 0000000001. |
| `mcc`, `mnc` | 999, 70 | The home network. The UE selects a cell broadcasting this PLMN. |
| `protectionScheme` | 0 | The null scheme: the SUCI contains the subscriber number unencrypted. Schemes 1 and 2 encrypt it with `homeNetworkPublicKey`, which is ignored here. |
| `routingIndicator` | `0000` | Part of the SUCI. It tells the network which UDM serves this subscriber. |
| `key`, `op`, `opType` | K, OPc, `OPC` | The secret key and operator key. They must equal what the core stores for this IMSI. `opType: OPC` means `op` holds OPc, the derived value Open5GS stores, rather than OP. |
| `amf` | `8000` | The authentication management field used in 5G-AKA. It matches the value `open5gs-dbctl` stores. |
| `imei`, `imeiSv` | | The device identity, sent to the network on request. |
| `tunNetmask` | 255.255.255.0 | Netmask of the `uesimtun` interfaces. |
| `gnbSearchList` | 127.0.0.1 | Where to look for gNBs over the simulated radio. |
| `uacAic`, `uacAcc` | all off | Unified access control classes, which decide whether the UE may access a congested cell. Off: an ordinary UE. |
| `sessions` | IPv4, `internet`, SST 1 | The PDU session to set up right after registration. `apn` is the DNN. |
| `configured-nssai`, `default-nssai` | SST 1 | The slices the UE is configured for and requests by default. |
| `integrity`, `ciphering` | IA1–IA3, EA1–EA3 | The algorithms the UE supports. The AMF picks one of each from its own preference list. |
| `integrityMaxRate` | full | The user-plane integrity protection rate the UE supports. |

## mcp

The optional MCP server. How to enable it and connect Cursor is in [mcp/README.md](../mcp/README.md).

### Build: mcp/Dockerfile

```dockerfile
FROM python:3.14-slim@sha256:9aaa474097d094040649f2162a627c0049b408f52138d980916788d80f04802f
ENV PYTHONUNBUFFERED=1
COPY requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir --disable-pip-version-check --root-user-action=ignore --require-hashes \
        -r /app/requirements.txt
COPY server.py /app/server.py
USER nobody
CMD ["python", "/app/server.py"]
```

`requirements.in` names the direct dependencies, the MCP Python SDK and pymongo. `requirements.txt` is generated from it with pip-compile and lists every package they need, each at one version with the hashes of its files. `--require-hashes` makes pip refuse any package or file that is not listed, so a rebuild installs the same files. `PYTHONUNBUFFERED=1` makes log lines appear in `docker compose logs` at once. The server runs as `nobody`, since it only opens sockets.

### Start: mcp/server.py

The program connects to MongoDB, defines the tools and serves them over HTTP:

- **MongoDB**: a pymongo client for `MONGODB_URI`. It connects on first use and reconnects by itself, so the server carries on after a restart of `mongodb` and simply finds an empty database. Tools are plain functions, which the SDK runs in worker threads.
- **Tools**: four functions registered with the SDK's `MCPServer`. A tool's docstring and its parameters' descriptions are what the client's model reads to decide how to call it. The SDK checks arguments against the declared types and patterns (digits for the IMSI, 32 hex digits for K and OPc) before the function runs. `add_subscriber` writes the same record as `open5gs-dbctl add`. The status values are the ones `open5gs-dbctl subscriber_status` and the WebUI set. A failure the tool expects, such as an unknown IMSI, is raised as `ToolError`, whose message reaches the model.
- **Transport**: `streamable_http_app(stateless_http=True, json_response=True)` serves MCP's Streamable HTTP transport at `/mcp`. Stateless means every request is handled on its own, without a session, so a client carries on after a server restart. JSON responses replace SSE streams, since every tool answers at once.
- **Host checks off**: for a server on localhost, the SDK only accepts requests whose `Host` header names localhost, against DNS rebinding. This server is reached through the host's network address, so the check is off and the token takes its place.
- **Token**: `RequireToken` wraps the app and answers `401` unless the `Authorization` header is `Bearer <MCP_TOKEN>`. It compares in constant time.
- **Server**: uvicorn on 0.0.0.0:8000. It handles SIGTERM itself, so the service needs no `init`.

## What `docker compose up -d --wait` does

1. Builds any image that does not exist yet (with `--build`, rebuilds changed ones).
2. Creates `5g_ran_net` and `5g_core_net`.
3. Starts the containers in dependency order. Each waits for what it needs to be started, or healthy where `depends_on` says `service_healthy`:
   - Right away: `nat`, `eupf`, `mongodb` and `nrf`. `nat` installs its rules, eUPF attaches XDP and waits for PFCP, and MongoDB starts and seeds the admin account.
   - After `nat`: `ueransim`, which idles.
   - Once the NRF answers: `scp`, which registers with it.
   - Once the SCP is registered: the other network functions, each of which registers through the SCP. The UDR and the PCF also wait for `mongodb`. The SMF associates with eUPF.
   - Once `mongodb` is healthy: `webui` and, with the `mcp` profile, `mcp`.
4. `--wait` returns once every container with a healthcheck reports healthy and the others are running.

On a typical run the NRF and MongoDB are up within two seconds and the SCP a second later. The other functions register within a few more seconds. About eight seconds after the start, the SMF is associated with eUPF, every function is registered, the WebUI answers, and `--wait` returns.
