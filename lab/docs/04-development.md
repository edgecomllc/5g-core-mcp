# Developing against the lab

This page is for using the lab day to day: what survives a restart, how to add subscribers and drive UEs, how your own code can reach each component, and how to capture traffic. It also covers changing configs and versions, and what to check when something does not work. How the containers are built is in [How the lab is built](02-build-and-startup.md).

## What "clean" means

| Action | Subscribers, sessions, logs, running gNB/UE | Changes made inside a running container |
|---|---|---|
| `docker compose restart` | Gone | Kept |
| `docker compose up -d --force-recreate --wait` | Gone | Gone |
| `docker compose down`, then `docker compose up -d --wait` | Gone | Gone |
| `docker compose up -d --build --wait` after editing this repository | Gone in the recreated containers | Gone in the recreated containers |

"Changes made inside a running container" means things like a tool you installed with `apt-get` or a file you edited through `docker compose exec`. They live in the container's writable layer, which a restart keeps and a recreation throws away. To be sure you are testing against the exact baseline, recreate. Anything you want to keep belongs in this repository or in your own containers, not in the running ones.

Restarting only one container breaks things that depend on it, so the simplest habit is to restart everything:

- **`mongodb`**: the subscribers are gone. Add them again. Registered UEs keep working until their next registration.
- **`amf`**: the gNB's SCTP association and all UE contexts are lost. Start `nr-gnb` and `nr-ue` again.
- **`smf`**: eUPF keeps forwarding the existing sessions, but the new SMF does not know them, so changing or releasing them fails. Restart `nr-ue`.
- **`nrf`**, **`scp`** and the other functions: every function registers again within about ten seconds. Existing sessions keep working. A UE that registers in the meantime may be rejected and has to be started again.
- **`eupf`**: the SMF notices within about 5 seconds through PFCP heartbeats, re-associates and re-sends its sessions. eUPF picks new uplink tunnel IDs for them, which the gNB does not know about, so existing sessions stop passing traffic. Restart `nr-ue`.
- **`nat`**: its connection tracking is lost, including the translation for the gNB's SCTP association. Restart `nr-gnb` and `nr-ue`.
- **`ueransim`**: the gNB and UEs stop. Start them again.

## Subscribers

The core starts with an empty database. A UE can only register if a subscriber with its IMSI, K and OPc exists.

With the command-line tool:

```bash
docker compose exec mongodb open5gs-dbctl add 999700000000001 465B5CE8B199B49FAA5F0A2EE238A6BC E8ED289DEBA952E4283B54E88E6183CA
docker compose exec mongodb open5gs-dbctl showfiltered
docker compose exec mongodb open5gs-dbctl remove 999700000000001
```

`open5gs-dbctl` without arguments lists all commands. The useful ones besides `add` are:

- `add_ue_with_slice`: add a subscriber with a specific DNN and slice.
- `static_ip`: give a subscriber a fixed UE address.
- `ambr_speed`: change a subscriber's maximum bitrate.
- `reset`: delete all subscribers.

With the WebUI at <http://localhost:9999> (login `admin` / `1423`): **Subscriber**, then **+**. The form is pre-filled with the same K, OPc and AMF field as `ueransim/ue.yaml`, so only the IMSI needs typing.

From Cursor or another MCP client, through the optional `mcp` container: it has tools to add, show and delete subscribers and to change their status. [mcp/README.md](../mcp/README.md) explains how to enable it and connect.

A new or changed subscriber applies from the UE's next registration. A UE that was rejected because the subscriber did not exist stops trying, so start `nr-ue` again after adding it.

Subscribers disappear with every restart. If your tests need a fixed set, keep the `open5gs-dbctl` commands in a script and run it after each start, or use the test subscribers below.

### Several UEs

`nr-ue -n 3` starts three UEs with consecutive IMSIs, starting from the one in `ue.yaml`, all with the same K and OPc. Each needs its own subscriber:

```bash
for i in 1 2 3; do
  docker compose exec mongodb open5gs-dbctl add 99970000000000$i 465B5CE8B199B49FAA5F0A2EE238A6BC E8ED289DEBA952E4283B54E88E6183CA
done
docker compose exec ueransim nr-ue -c config/ue.yaml -n 3
```

The UEs get the TUN interfaces `uesimtun0`, `uesimtun1` and `uesimtun2`, in the order their sessions come up. For different keys or settings per UE, add more UE config files to `ueransim/`, add them to the `COPY` line in `ueransim/Dockerfile` and rebuild.

### Test subscribers

`scripts/test-subscribers.sh` adds 20 subscribers with different subscription data, IMSIs 999700000000101 to 999700000000120, for testing code that works with subscribers:

```bash
scripts/test-subscribers.sh          # add them, replacing earlier copies
scripts/test-subscribers.sh remove   # delete them
```

It leaves other subscribers alone. Running it again resets the 20 to their defined state, for example after your code changed them. The profiles are defined in `open5gs/test-subscribers.js`, which the script runs with `mongosh` in the `mongodb` container.

All but 119 have the lab UE's K and OPc, so one command starts a UE for each:

```bash
docker compose exec ueransim nr-ue -c config/ue.yaml -i imsi-999700000000101 -n 20
```

Each has the MSISDN 99970000 followed by the last three digits of its IMSI. What differs, and what happens with a UE started this way:

| IMSI ends in | Subscription | With the lab's UE |
|---|---|---|
| 101 | Defaults of `open5gs-dbctl add`: IPv4v6, 1 Gbps, 5QI 9, ARP 8 | Registers, gets a session |
| 102 | IPv4 session only | Registers, gets a session |
| 103, 104, 105 | 100 Mbps, 10 Mbps, 1 Mbps for the UE and its session | Registers, gets a session with that limit in eUPF |
| 106 | 50 Mbps down, 5 Mbps up | Registers, gets a session with that limit in eUPF |
| 107, 108, 109 | 5QI 8 with ARP 7, 5QI 7 with ARP 5, 5QI 6 with ARP 3. 108 may pre-empt others and cannot be pre-empted | Registers, gets a session |
| 110, 111 | Static IPv4 address 10.45.1.110, and 10.45.1.111 with an IPv4-only session | Registers, gets a session with that address |
| 112 | Second DNN `ims`, with 5QI 5 and ARP 1 | Registers, gets an `internet` session |
| 113 | Extra slices SST 2 and SST 1 with SD 000001, which the lab's AMF does not serve | Registers on SST 1, gets a session |
| 114 | Barred: Subscriber-Status 1, Operator-Determined-Barring 0 (all packet services) | Registers, gets a session: only a 4G core enforces barring |
| 115 | Two MSISDNs and an IMEISV | Registers, gets a session |
| 116 | IPv6 session only | Registers. The SMF assigns an IPv6 address, which UERANSIM cannot use, so the UE keeps retrying the session |
| 117 | DNN `ims` only | Registers. The AMF refuses the `internet` session: `DNN_NOT_SUPPORTED_OR_NOT_SUBSCRIBED` |
| 118 | AMF field 0000, without the bit 5G authentication requires | The UE refuses the authentication (`NON_5G_AUTHENTICATION_UNACCEPTABLE`) and the core rejects it |
| 119 | Its own K and OPc | The UE refuses the authentication (`MAC_FAILURE`) and the core rejects it |
| 120 | Static IPv4 address 10.46.0.120, outside the SMF's pools | Registers, gets the address, but no replies come back: the NAT only routes and translates 10.45.0.0/16 |

There is no subscriber whose slices the AMF serves none of. The AMF rejects such a registration with cause 62, and UERANSIM 3.3.0's `nr-ue` aborts on that message, taking every UE in the same process with it.

## Running the gNB and UEs

In the foreground, each in its own terminal, stopped with Ctrl+C:

```bash
docker compose exec ueransim nr-gnb -c config/gnb.yaml
docker compose exec ueransim nr-ue -c config/ue.yaml
```

In the background, with the output in log files (useful in scripts):

```bash
docker compose exec -d ueransim sh -c 'nr-gnb -c config/gnb.yaml > /tmp/gnb.log 2>&1'
docker compose exec -d ueransim sh -c 'nr-ue -c config/ue.yaml > /tmp/ue.log 2>&1'
docker compose exec ueransim tail -f /tmp/ue.log
docker compose exec ueransim sh -c 'kill $(pidof nr-ue) $(pidof nr-gnb)'
```

A UE's address is not fixed. A fresh core hands out 10.45.0.2 first, but after a UE restart the old session may still hold that address for a while, and the new session gets the next one. Read the current address from the interface:

```bash
docker compose exec ueransim ip -4 -br addr show uesimtun0
```

### nr-cli

`nr-cli` controls a running gNB or UE. `--dump` lists them:

```bash
$ docker compose exec ueransim nr-cli --dump
UERANSIM-gnb-999-70-1
imsi-999700000000001
```

Some commands:

```bash
docker compose exec ueransim nr-cli imsi-999700000000001 -e status
docker compose exec ueransim nr-cli imsi-999700000000001 -e ps-list
docker compose exec ueransim nr-cli imsi-999700000000001 -e "ps-release 1"
docker compose exec ueransim nr-cli imsi-999700000000001 -e "ps-establish IPv4 --sst 1 --dnn internet"
docker compose exec ueransim nr-cli imsi-999700000000001 -e "deregister normal"
docker compose exec ueransim nr-cli UERANSIM-gnb-999-70-1 -e ue-list
docker compose exec ueransim nr-cli UERANSIM-gnb-999-70-1 -e amf-list
```

`-e commands` lists all commands of a node, and `-e "<command> --help"` explains one.

### Sending your traffic through a UE

Traffic only goes through the 5G network if its source is the UE's address. Otherwise it leaves through the container's normal route. The options:

- Programs with an interface option: `ping -I uesimtun0`, or `curl --interface uesimtun0` if you install curl.
- Programs without one: `nr-binder` makes every socket a program opens bind to the UE address. It must run from `/opt/ueransim/build`, and it passes the arguments on unquoted, so none of them may contain spaces:

  ```bash
  docker compose exec -w /opt/ueransim/build ueransim ./nr-binder 10.45.0.2 my-client --server 1.2.3.4
  ```

  It does not work with `ping`, which picks its source address itself.
- Your own container that shares `ueransim`'s network namespace sees `uesimtun0` too (see [Your own containers](#your-own-containers)).

To check that packets really went through the tunnel, compare eUPF's GTP-U counter before and after:

```bash
docker compose exec eupf wget -qO- http://127.0.0.1:8080/api/v1/packet_stats | grep rx_gtp_pdu
```

## Reaching the components

The host has an address on both lab networks (10.1.0.254 and 10.2.0.254), so code on the host can reach every container address directly:

| What | From the host | Notes |
|---|---|---|
| eUPF REST API | `http://10.2.0.3:8080/api/v1/...` | Also on 10.1.0.3. Endpoints: `config`, `pfcp_associations`, `pfcp_sessions`, `packet_stats`, `xdp_stats`, `route_stats`, `qer_map` |
| eUPF metrics | `http://10.2.0.3:9090/metrics` | Prometheus format |
| eUPF PFCP | `10.2.0.3:8805`, UDP | For your own PFCP client acting as an SMF |
| AMF NGAP | `10.2.0.5:38412`, SCTP | A gNB of your own can connect directly, without the NAT |
| SMF PFCP | `10.2.0.4:8805`, UDP | |
| Network functions' SBI | `http://10.2.0.<n>:7777`, HTTP/2 without TLS | One address per function, listed in [How the lab is built](02-build-and-startup.md#configuration-open5gsconfig). The NRF is 10.2.0.10, the SCP 10.2.0.200 |
| Network functions' metrics | `http://10.2.0.5:9090/metrics` (AMF), `10.2.0.4:9090` (SMF), `10.2.0.13:9090` (PCF) | Prometheus format |
| WebUI | `http://localhost:9999` | Also `http://10.2.0.31:9999` |
| MongoDB | `mongodb://10.2.0.30/open5gs` | No authentication. Subscribers are in the `subscribers` collection |
| MCP server | `http://localhost:8000/mcp` | Only with the `mcp` profile, and on the host's other addresses too. Needs the token, see [mcp/README.md](../mcp/README.md) |

Some examples:

```bash
# NF instances registered with the NRF. SBI is HTTP/2 without TLS.
curl -s --http2-prior-knowledge http://10.2.0.10:7777/nnrf-nfm/v1/nf-instances
# Discovery, as the AMF does it when looking for an SMF
curl -s --http2-prior-knowledge "http://10.2.0.10:7777/nnrf-disc/v1/nf-instances?target-nf-type=SMF&requester-nf-type=AMF"
# AMF metrics: connected gNBs, UEs, sessions
curl -s http://10.2.0.5:9090/metrics
# The subscriber database
docker compose exec mongodb mongosh open5gs --eval 'db.subscribers.find()'
```

If the host's curl lacks HTTP/2, run the same commands in any of the network functions' containers, for example `docker compose exec amf curl ...`.

### Your own containers

Compose reads `docker-compose.override.yml` next to `docker-compose.yml` automatically. That keeps your additions out of the baseline file. Two ways to attach a container:

```yaml
services:
  # On core_net with its own address, like another network function or a server at the core site
  my-smf-client:
    build: ./my-smf-client
    networks:
      core_net:
        ipv4_address: 10.2.0.100

  # In UERANSIM's network namespace: uesimtun0 is there once a UE is up
  my-ue-app:
    build: ./my-ue-app
    network_mode: service:ueransim
```

The lab's containers use .1 to .32 and .200 on `core_net`, and Docker's gateway is .254, so pick an address from .100 to .199. A plain `docker run` works too, for example `docker run --rm -it --network 5g_core_net --ip 10.2.0.100 <image>`, or `--network container:ueransim`.

### Testing your own builds of the components

The configs and start scripts do not depend on how the software got into the image. To run a modified component:

- **eUPF**: build an image from your fork with eUPF's own Dockerfile and use it in the `FROM` line of `eupf/Dockerfile`.
- **Open5GS**: build your fork from source in an extra build stage of `open5gs/Dockerfile`, as described in Open5GS's "Building Open5GS from Sources" guide, and install it in the `nf` stage in place of the packages. Keep `config/` and `healthcheck.sh`. Because every network function has its own container, you can also swap in just one. In `docker-compose.override.yml`, give its service your image and drop the lab's build:

  ```yaml
  services:
    amf:
      build: !reset null
      image: my-open5gs-amf
  ```

  Your image has to run the function with the lab's config for it, here `open5gs-amfd -c /etc/open5gs/amf.yaml` with `open5gs/config/amf.yaml`, and should keep `healthcheck.sh` and the `NF` variable, which the healthcheck uses.
- **UERANSIM**: point `git clone` in `ueransim/Dockerfile` at your fork and change the tag and commit.

## Capturing traffic

Each lab network is a bridge on the host, named `br-` plus the first 12 characters of the network ID:

```bash
for n in 5g_ran_net 5g_core_net; do echo "$n br-$(docker network inspect -f '{{.Id}}' $n | cut -c1-12)"; done
```

| Bridge | Carries |
|---|---|
| `ran_net` | N2 between the gNB and `nat`, N3 GTP-U between the gNB and eUPF |
| `core_net` | N2 between `nat` and the AMF, N4 PFCP, the SBI between the network functions, their database traffic, N6 between eUPF, `nat` and the host |

Capture on the host with `sudo tcpdump -i br-<id> -w ran.pcap`. Without sudo, a tool container in the host's network namespace can do it:

```bash
docker run --rm --network host -v "$PWD:/out" nicolaka/netshoot tcpdump -i br-<id> -w /out/ran.pcap
```

To capture one network function's traffic only, filter on its address, for example `host 10.2.0.5` for the AMF.

Notes for reading captures:

- Wireshark decodes NGAP and the NAS messages inside it, PFCP on port 8805 and GTP-U on port 2152 automatically. NAS is readable because the AMF selects null ciphering (NEA0).
- For SBI, tell Wireshark to decode TCP port 7777 as HTTP2 (**Analyze → Decode As**).
- Capture N3 and N6 on the host bridges, not inside `eupf`. Packets that eUPF's XDP program forwards bypass the capture points inside its container, so `tcpdump` in there only shows what XDP passes to the kernel.

## Logs

```bash
docker compose logs -f amf smf eupf
docker compose exec smf tail -f /var/log/open5gs/smf.log
```

Each network function writes to its container's output and to its own file in `/var/log/open5gs/` in its container. MongoDB writes to `/var/log/mongodb/mongod.log` in `mongodb`. UERANSIM logs to its terminal or to the files you redirect it to.

More detail:

- **Open5GS**: add `level: debug` (or `trace`) under `logger:` in the function's file in `open5gs/config/`.
- **eUPF**: add `logging_level: debug` (or `trace`) to `eupf/config.yml`.
- **UERANSIM** always logs at debug level.

## Changing configuration

Edit the file in this repository, then rebuild and recreate that service:

```bash
docker compose up -d --build --wait amf
```

Then redo whatever the recreation lost (see [What "clean" means](#what-clean-means)). Every Open5GS function's config is in `open5gs/config/`, so it can be edited there.

PLMN, TAC and slices must match in three places: `amf.yaml` (and `nssf.yaml` for slices), `gnb.yaml` and `ue.yaml`. The UE's K and OPc must match its subscriber.

## Versions

| Component | Pinned in | Finding the values for an update |
|---|---|---|
| Ubuntu base | Digest in the `FROM` lines of `nat/`, `open5gs/` and `ueransim/Dockerfile` | `docker buildx imagetools inspect ubuntu:24.04` |
| Open5GS packages | `OPEN5GS_DEB_VERSION` | `docker run --rm 5g/open5gs-nrf:2.8.0 sh -c 'apt-get update -qq && apt-cache madison open5gs'` |
| Open5GS source (WebUI, `open5gs-dbctl`) | `OPEN5GS_VERSION`, `OPEN5GS_SRC_SHA256` | `curl -fsSL https://github.com/open5gs/open5gs/archive/refs/tags/v<version>.tar.gz \| sha256sum` |
| MongoDB, mongosh | `MONGODB_VERSION`, `MONGOSH_VERSION` | `apt-cache madison mongodb-org-server mongodb-mongosh`, the same way as for Open5GS |
| Node.js | `NODE_VERSION`, `NODE_SHA256` | `https://nodejs.org/dist/v<version>/SHASUMS256.txt`, line for `linux-x64.tar.xz` |
| eUPF | Digest in `eupf/Dockerfile` | `docker buildx imagetools inspect ghcr.io/edgecomllc/eupf:<version>` |
| UERANSIM | `UERANSIM_VERSION`, `UERANSIM_COMMIT` | `git ls-remote --tags https://github.com/aligungr/UERANSIM.git` |
| Repository keys | `OPEN5GS_PPA_KEY`, `MONGODB_KEY` | Only change them if the publisher announces a new key |

After an update, change the image tags in `docker-compose.yml` to the new versions too, then rebuild with `docker compose up -d --build --wait`. The packaged Open5GS configs may change between versions, so compare `open5gs/config/` with the new package's files.

### Limits of reproducibility

Pinning makes two builds from this repository identical in everything that matters, with two gaps:

- **The Open5GS PPA only publishes its newest build.** Once it moves past `2.8.0~noble5`, building the core from scratch fails at `apt-get install` with a "version not found" error. It never silently installs a different version. Images you already built keep working.
- **Ubuntu libraries are not pinned one by one.** The packages pulled in as dependencies come from the Ubuntu archive at build time and can receive security updates between builds.

To give everyone exactly the same bytes, build once and share the images instead of rebuilding:

```bash
docker save $(docker compose config --images) | gzip > 5g-images.tar.gz
docker load -i 5g-images.tar.gz
docker compose up -d --wait
```

Without `--build`, Compose uses the loaded images and only builds images that are missing. Pushing the images to a registry works the same way.

## Security

This is a lab. The WebUI uses the default login and its dependencies have known vulnerabilities, so it is published on `localhost` only. eUPF's REST API and MongoDB have no authentication and are reachable from the host and from every container on the lab networks. Do not publish more ports or run the lab on a shared network without changing that.

The MCP server is the exception: with the `mcp` profile, port 8000 is published on all of the host's addresses, protected only by its token over plain HTTP. Anyone on the network who learns the token can change the subscribers.

## Troubleshooting

| Symptom | Likely cause and fix |
|---|---|
| `docker compose up` rejects `interface_name` or `gw_priority` | Docker or Compose is too old. Use Docker Engine 28.1+ and Compose 2.36+. |
| `eupf` exits or never gets healthy | `docker compose logs eupf`. XDP errors mean the kernel does not support it, for example under Docker Desktop. A missing association means the SMF has not come up: check `docker compose logs smf`. |
| A network function exits | `docker compose logs <name>` shows why, for example `docker compose logs amf`. |
| A network function stays unhealthy | The NRF does not list it as registered. Check that `nrf` and `scp` are healthy, then `docker compose logs <name> scp nrf`. |
| `nr-gnb` cannot connect over SCTP | Check that `nat` is running and `docker compose exec nat iptables -t nat -S` shows the rules. If the gNB cannot even create an SCTP socket, the host's `sctp` kernel module is missing or blocked. Some distributions block it by default. Unblock it and run `sudo modprobe sctp`. |
| NG Setup fails | PLMN, TAC or slice in `gnb.yaml` do not match `amf.yaml`. |
| `Initial Registration failed [FIVEG_SERVICES_NOT_ALLOWED]` | No subscriber for this IMSI. Add it and start `nr-ue` again. |
| Authentication fails with a MAC failure | K or OPc in `ue.yaml` differ from the subscriber's. |
| One `Authentication failure(Synch failure)` in the core log | Normal for a new subscriber: the sequence numbers are resynchronized and the next attempt succeeds. |
| UE has `uesimtun0`, but ping gets no replies | Separate DNS from the data path with `ping -I uesimtun0 8.8.8.8`. Then check `rx_gtp_pdu` in eUPF's `packet_stats` (do packets arrive?), the FAR to 10.1.0.2 in `pfcp_sessions` (is the downlink set up?), and the host's internet access. After restarting only `eupf` or `nat`, restart the UE. |
| Ping through `uesimtun0` works for a while, then stops for good. The UE log shows `Radio link failure detected` | The host wakes programs up late, as some VMs do when they are idle. Check with `python3 keep-awake/check-stalls.py` on the host, and see [keep-awake](../keep-awake/README.md) for a workaround. Restart `nr-gnb` and `nr-ue` to recover. Restarting the containers does not help. |
| `nrf.log` keeps showing `No heartbeat`, and the NFs register again | Same cause: heartbeats arrive more than 1 s late. Same workaround. |
| `mcp` exits with `MCP_TOKEN is not set` | The `mcp` profile is active but there is no token. Add `MCP_TOKEN` to `.env`, see [mcp/README.md](../mcp/README.md). |
| Cursor cannot use the 5g-lab MCP server | `curl -s -o /dev/null -w '%{http_code}' http://<host>:8000/mcp` from Cursor's machine: no answer means the host or port is unreachable, `401` means the server runs, so check the token in Cursor's `Authorization` header. |
