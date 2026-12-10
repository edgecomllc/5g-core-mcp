# 5G SA lab: Open5GS + eUPF + UERANSIM in Docker

A small 5G standalone network on one Linux host, for testing code against a known baseline. Every component is a freshly installed, version-pinned build, and every container start begins from that same clean state: the core has no subscribers and no sessions, and nothing carries over from the previous run.

| Container | Role | Software |
|---|---|---|
| `ueransim` | Radio side: a simulated base station (gNB) and phone (UE) | UERANSIM v3.3.0 |
| `nat` | Router between the radio site, the core site and the internet | Ubuntu 24.04, iptables |
| `amf`, `smf`, `nrf`, `scp`, `ausf`, `udm`, `udr`, `pcf`, `nssf`, `bsf` | 5G core control plane, one container per network function | Open5GS 2.8.0 |
| `mongodb` | Subscriber database, with Open5GS's `open5gs-dbctl` | MongoDB 8.0.34 |
| `webui` | Open5GS's web interface for subscribers | Open5GS 2.8.0 WebUI |
| `eupf` | 5G core user plane (UPF), forwarding in the kernel with eBPF/XDP | eUPF 0.7.2 |
| `mcp` | Optional: MCP server for managing subscribers from Cursor | MCP Python SDK 2.3.0, pymongo 4.19.0 |

```
  ran_net 10.1.0.0/24               internet              core_net 10.2.0.0/24
                                        ▲
  ┌──────────────┐  N2 NGAP   ┌─────────┴────┐  N2 NGAP   ┌──────────────┐
  │   ueransim   │───────────►│     nat      │───────────►│     amf      │
  │   10.1.0.2   │            │ ran  10.1.0.1│            │   10.2.0.5   │
  │ nr-gnb nr-ue │            │ core 10.2.0.1│            └──────┬───────┘
  └──────┬───────┘            └──────▲───────┘                   │ SBI
         │                           │ N6 IP        ┌────────────┴─────────────┐
         │                           │              │ nrf scp ausf udm udr pcf │
         │                           │              │ nssf bsf mongodb webui   │
         │                           │              │ one container each       │
         │                           │              └────────────┬─────────────┘
         │                           │                           │ SBI
         │ N3 GTP-U           ┌──────┴────────────┐  N4 PFCP ┌───┴──────────┐
         └───────────────────►│       eupf        │◄─────────│     smf      │
                              │ ran  10.1.0.3     │          │   10.2.0.4   │
                              │ core 10.2.0.3     │          └──────────────┘
                              └───────────────────┘
```

N2 is the signalling link between the base station and the core, N3 the tunnel that carries the phone's packets, N4 the link on which the core's session manager (SMF) programs the user plane, N6 the exit to the internet, and the SBI the HTTP/2 interface on which the core's network functions talk to each other. [5G basics](docs/01-5g-basics.md) explains them.

## Requirements

- Linux on x86-64. eUPF attaches XDP programs to the containers' interfaces, so it needs a real Linux kernel (not Docker Desktop's VM on macOS or Windows).
- Docker Engine 28.1 or newer and Docker Compose 2.36 or newer. Older versions reject `interface_name` in `docker-compose.yml`.
- Internet access while building, and for the UE to reach anything.

## Quick start

```bash
docker compose up -d --build --wait
```

The first build takes a few minutes. `--wait` returns once eUPF is associated with the SMF and the WebUI answers.

The core starts with no subscribers. Add the one that `ueransim/ue.yaml` describes:

```bash
docker compose exec mongodb open5gs-dbctl add 999700000000001 465B5CE8B199B49FAA5F0A2EE238A6BC E8ED289DEBA952E4283B54E88E6183CA
```

Cursor can manage subscribers too, through the optional MCP server in [mcp/](mcp/README.md). For 20 test subscribers with different subscription data, run `scripts/test-subscribers.sh` (see [Test subscribers](docs/04-development.md#test-subscribers)).

Start the base station and the phone, each in its own terminal (Ctrl+C stops them):

```bash
docker compose exec ueransim nr-gnb -c config/gnb.yaml
docker compose exec ueransim nr-ue -c config/ue.yaml
```

When the UE log shows `TUN interface[uesimtun0, 10.45.0.2] is up`, send traffic through the 5G tunnel:

```bash
docker compose exec ueransim ping -I uesimtun0 -c 4 google.com
```

The WebUI is at <http://localhost:9999> (login `admin` / `1423`).

`docker compose restart` or `docker compose down` followed by `up` brings everything back to the clean state: subscribers, sessions, logs and UE state are gone.

## Repository layout

| Path | Contents |
|---|---|
| `docker-compose.yml` | Networks, addresses and run-time settings of all containers |
| `nat/` | NAT image and its start script (port forwarding and routing between the sites) |
| `eupf/` | eUPF image: pinned upstream image, `config.yml`, start script |
| `open5gs/` | Images built from the Open5GS release: one per network function, `mongodb` and `webui`. `config/` holds each function's config |
| `ueransim/` | UERANSIM image built from a pinned release; `gnb.yaml` and `ue.yaml` |
| `mcp/` | Optional MCP server for managing subscribers from Cursor, see its README |
| `scripts/` | `test-subscribers.sh`: adds or removes 20 test subscribers with different subscription data. `simulate-traffic.py`: a day of subscriber traffic, subscriber errors and network faults, for log analysis (see [Simulating a day of traffic](docs/04-development.md#simulating-a-day-of-traffic)) |
| `keep-awake/` | Workaround for VMs that wake up late: a systemd service for the host, see its README |
| `docs/` | Documentation, see below |

## Documentation

Read in this order if 5G core networks are new to you:

1. [5G basics](docs/01-5g-basics.md): the network functions, interfaces, identifiers and procedures the lab uses.
2. [How the lab is built and started](docs/02-build-and-startup.md): every Dockerfile, config and start script, step by step.
3. [Call flow](docs/03-call-flow.md): what happens on the wire from starting the gNB to a ping reply, with this lab's addresses and log lines.
4. [Developing against the lab](docs/04-development.md): clean-state rules, subscribers, reaching the components from your code, capturing traffic, changing configs and versions, troubleshooting.
