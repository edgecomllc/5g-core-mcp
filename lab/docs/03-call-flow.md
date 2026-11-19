# Call flow: from starting the gNB to a ping reply

This page follows one run of the lab on the wire: the gNB connecting, the UE registering and getting a data session, and one ping going out to the internet and back. Each step names the containers, addresses and protocols involved and shows the log lines it produces. The terms are explained in [5G basics](01-5g-basics.md), and the configs referred to in [How the lab is built](02-build-and-startup.md).

To follow along, start the stack, add the subscriber as in the [README](../README.md), and keep the logs of the core functions that appear below and of eUPF open in a terminal:

```bash
docker compose logs -f amf udr smf eupf
```

Compose prefixes each line with the container's name. The excerpts below leave that prefix out.

## 1. The gNB connects to the AMF: NG Setup

`docker compose exec ueransim nr-gnb -c config/gnb.yaml`

1. `nr-gnb` opens an SCTP association from its `ngapIp` 10.1.0.2 to its configured AMF, 10.1.0.1:38412. That address is the `nat` container.
2. In `nat`, the DNAT rule rewrites the destination to the AMF's 10.2.0.5:38412 and the packet is routed out of `core`. On the way out, the source is rewritten to `nat`'s own 10.2.0.1. Connection tracking reverses both changes on every reply, so the gNB only ever sees 10.1.0.1.
3. The AMF accepts the association. It sees the gNB as 10.2.0.1.
4. The gNB sends an NGAP **NG Setup Request**: its gNB ID, the PLMN 999/70, the tracking area (TAC 1) and its slice (SST 1).
5. The AMF checks them against its `tai` and `plmn_support` lists and answers with an **NG Setup Response**, which carries its name, GUAMI and supported PLMNs. A mismatch would get an NG Setup Failure instead.

gNB output:

```
[sctp] [info] Trying to establish SCTP connection... (10.1.0.1:38412)
[sctp] [info] SCTP connection established (10.1.0.1:38412)
[ngap] [debug] Sending NG Setup Request
[ngap] [debug] NG Setup Response received
[ngap] [info] NG Setup procedure is successful
```

`amf` log:

```
[amf] INFO: gNB-N2 accepted[10.2.0.1]:40107 in ng-path module
[amf] INFO: [Added] Number of gNBs is now 1
```

The SCTP association stays up from now on. All later signalling between this gNB and the AMF, for every UE, travels over it.

## 2. The UE finds the cell

`docker compose exec ueransim nr-ue -c config/ue.yaml`

1. `nr-ue` searches for a gNB at the addresses in its `gnbSearchList`, 127.0.0.1. The simulated radio is UDP between the two processes.
2. It finds the cell, checks that it broadcasts the UE's PLMN (999/70), and camps on it.
3. It opens an RRC connection to the gNB, the radio-side signalling connection.

```
[nas] [info] Selected plmn[999/70]
[rrc] [info] Selected cell plmn[999/70] tac[1] category[SUITABLE]
[rrc] [info] RRC connection established
```

## 3. Registration and authentication

1. The UE sends a NAS **Registration Request** with its SUCI. With protection scheme 0 the SUCI holds the subscriber number unencrypted: `suci-0-999-70-0000-0-0-0000000001`. The gNB wraps it in an NGAP **Initial UE Message** and sends it to the AMF over the SCTP association. The gNB and the AMF each assign the UE an NGAP ID, which later messages for this UE carry.
2. The AMF does not know the UE yet, so it starts authentication. Over SBI, as HTTP/2 requests from one container to another, each through the SCP at 10.2.0.200:
   - AMF → AUSF: authenticate this SUCI.
   - AUSF → UDM: generate an authentication vector. The UDM converts the SUCI to the SUPI (`imsi-999700000000001`).
   - UDM → UDR: read the subscriber's K, OPc, AMF field and SQN. The UDR reads them from MongoDB.
   - The UDM computes a 5G-AKA vector: a random challenge (RAND), an authentication token (AUTN, which proves the network knows K) and the expected response. It then increments the stored SQN.
3. The AMF sends a NAS **Authentication Request** with RAND and AUTN.
4. The UE checks AUTN using its own K and OPc, and checks that the SQN inside it is newer than the last one it accepted. For a newly added subscriber the two sides' SQNs do not match, so the first attempt fails with a **synchronization failure**. The UE's answer carries its own SQN, protected with K, and the core resynchronizes and sends a new challenge. That one passes, and the UE answers with its response (RES\*).
5. The AUSF compares RES\* with the expected value. Both sides now derive the same keys from K, without ever sending K.
6. The AMF sends a **Security Mode Command** with the algorithms it chose from `amf.yaml`: integrity NIA2, ciphering NEA0 (none). From here on every NAS message is integrity-protected. The UE answers with **Security Mode Complete**.
7. The AMF registers itself with the UDM as the UE's serving AMF and fetches its subscription. It also creates an access policy with the PCF.
8. The AMF sends **Registration Accept** with a temporary identity (5G-GUTI) and the allowed slices. It travels to the gNB inside an NGAP **Initial Context Setup Request**, which also gives the gNB the UE's security context. The UE answers with **Registration Complete**. Then the AMF sends a **Configuration Update Command** with the network name and time.

UE output:

```
[nas] [debug] Authentication Request received
[nas] [debug] Sending Authentication Failure due to SQN out of range
[nas] [debug] Authentication Request received
[nas] [debug] Security Mode Command received
[nas] [debug] Selected integrity[2] ciphering[0]
[nas] [debug] Registration accept received
[nas] [info] Initial Registration is successful
```

`amf` log, where `[gmm]` is the AMF's mobility management:

```
[amf] INFO: InitialUEMessage
[amf] INFO: [suci-0-999-70-0000-0-0-0000000001] Unknown UE by SUCI
[gmm] INFO: Registration request
[gmm] WARNING: [suci-0-999-70-0000-0-0-0000000001] Authentication failure(Synch failure[count=0])
[gmm] INFO: [imsi-999700000000001] Registration complete
```

The synchronization failure is expected once per new subscriber.

If the subscriber has not been added, the UDR finds nothing and the AMF rejects the registration with cause 7, "5GS services not allowed". In the `udr` and `amf` logs:

```
[udr] WARNING: [imsi-999700000000001] Cannot find SUPI in DB
[amf] WARNING: [suci-0-999-70-0000-0-0-0000000001] Registration reject [7]
```

On the UE side this shows up as `Initial Registration failed [FIVEG_SERVICES_NOT_ALLOWED]`. The UE then treats its SIM as invalid and stops trying, so after adding the subscriber you have to start `nr-ue` again.

## 4. PDU session establishment

Right after registration the UE asks for the session listed in `ue.yaml`.

1. The UE sends a NAS **PDU Session Establishment Request**: session ID 1, type IPv4, DNN `internet`, slice SST 1. It is wrapped in an uplink NAS transport message to the AMF.
2. The AMF finds an SMF through the NRF and asks it to create a session context (`POST /nsmf-pdusession/v1/sm-contexts`).
3. The SMF fetches the session part of the subscription from the UDM and creates a session policy with the PCF. It allocates an address from its pool, 10.45.0.2.
4. The SMF sends a **PFCP Session Establishment Request** to eUPF, from 10.2.0.4 to 10.2.0.3:8805. It contains:
   - an uplink PDR: "GTP-U from the access side, with a tunnel ID for you to choose; remove the GTP-U header". Its FAR says "forward to the core side (N6)";
   - a downlink PDR: "packets to 10.45.0.2 from the core side". Its FAR says "buffer", because the gNB's end of the tunnel is not known yet;
   - a QER (QFI 1, maximum 1 Gbit/s each way, from the subscription) and a URR;
   - two more PDRs, which carry IPv6 router solicitations from the UE to the SMF and the SMF's answers back. With an IPv4 session they are never used.
5. Because of FTUP, eUPF picks the uplink tunnel ID itself (TEID 1) and returns it with its N3 address, 10.1.0.3. The SMF logs that it will use that address.
6. The SMF gives the AMF two messages: a NAS **PDU Session Establishment Accept** for the UE (address 10.45.0.2, QoS rules, DNS servers) and session info for the gNB (eUPF's tunnel endpoint 10.1.0.3 with TEID 1, QoS flow 1).
7. The AMF sends the gNB an NGAP **PDU Session Resource Setup Request** with both. The gNB sets up the radio side, picks its own tunnel ID for downlink (TEID 1 as well, which is a coincidence) and passes the NAS accept to the UE. Its **PDU Session Resource Setup Response** carries its end of the tunnel, 10.1.0.2 with TEID 1.
8. The AMF passes that to the SMF, which sends eUPF a **PFCP Session Modification Request**. The downlink FAR changes from "buffer" to "forward, adding a GTP-U header with TEID 1, to 10.1.0.2".
9. `nr-ue` creates the TUN interface `uesimtun0` with 10.45.0.2, plus a routing rule that sends packets from 10.45.0.2 into it.

UE output:

```
[nas] [debug] Sending PDU Session Establishment Request
[nas] [debug] PDU Session Establishment Accept received
[nas] [info] PDU Session establishment is successful PSI[1]
[app] [info] Connection setup for PDU session[1] is successful, TUN interface[uesimtun0, 10.45.0.2] is up.
```

gNB output:

```
[ngap] [debug] Initial Context Setup Request received
[ngap] [info] PDU session resource(s) setup for UE[1] count[1]
```

`smf` log:

```
[smf] INFO: UE SUPI[imsi-999700000000001] DNN[internet] IPv4[10.45.0.2] IPv6[]
[gtp] INFO: gtp_connect() [10.1.0.3]:2152
```

eUPF log:

```
INF Got Session Establishment Request from: 10.2.0.4.
INF Session Establishment Request from 10.2.0.4 accepted.
INF Got Session Modification Request from: 10.2.0.4.
INF Updating FAR info: 1, {FarInfo:{Action:2 OuterHeaderCreation:1 Teid:1 RemoteIP:33554698 ...
```

`Action:2` is "forward", and `RemoteIP:33554698` is 10.1.0.2 written as a 32-bit number in little-endian byte order. The installed rules are readable through eUPF's API:

```bash
docker compose exec eupf wget -qO- http://127.0.0.1:8080/api/v1/pfcp_sessions
```

In that output:

- PDR 1, with `"Ipv4": "10.45.0.2"`, matches downlink packets for the UE.
- PDR 2, with `"Teid": 1` and `"Allocated": true` (eUPF chose the TEID), matches uplink GTP-U from the gNB.
- PDRs 3 and 4 are the IPv6 router solicitation paths.
- The FAR with `"remote_ip": "10.1.0.2"` and `"teid": 1` is the downlink tunnel to the gNB. The one with `"remote_ip": "0.0.0.0"` and no outer header forwards uplink packets to N6.
- A PDR's `FarId` and `QerId` refer to eUPF's internal numbers, shown as `GlobalId` in the FARs and QERs, not to the SMF's IDs.

## 5. A ping, uplink

`docker compose exec ueransim ping -I uesimtun0 -c 4 google.com`

The name `google.com` is resolved before anything enters the tunnel, through the container's normal resolver (Docker's DNS). Only the ICMP packets themselves are bound to `uesimtun0`.

| Hop | Where | What the packet looks like |
|---|---|---|
| 1 | `ueransim`: ping → `uesimtun0` | IP 10.45.0.2 → 142.251.13.139, ICMP echo request |
| 2 | `ueransim`: `nr-ue` → `nr-gnb` | The same packet inside a simulated radio message on 127.0.0.1 |
| 3 | `ran_net`: gNB → eUPF | Outer IP 10.1.0.2 → 10.1.0.3, UDP 2152 → 2152, GTP-U TEID 1, QFI 1. Inner: 10.45.0.2 → 142.251.13.139 |
| 4 | `core_net`: eUPF → `nat` | IP 10.45.0.2 → 142.251.13.139, outer headers removed |
| 5 | `core_net`: `nat` → Docker host | IP 10.2.0.1 → 142.251.13.139, source rewritten by `nat` |
| 6 | Docker host → internet | Host's address → 142.251.13.139, source rewritten again by Docker |

What happens in each container:

- **`nr-ue`** reads the packet from the TUN device and passes it to the gNB over the simulated radio.
- **`nr-gnb`** looks up the UE's session, adds the GTP-U header with eUPF's tunnel ID (1) and sends it from its `gtpIp` to eUPF's N3 address.
- **eUPF**: the XDP program on `ran` sees UDP port 2152 to 10.1.0.3. It looks up TEID 1 in the uplink PDR map, checks the QER gate and bitrate, and counts the packet for the URR. As the FAR says, it removes the outer IP, UDP and GTP-U headers. It asks the kernel's routing table for the next hop of 142.251.13.139, which is the default route via 10.2.0.1 on `core`, writes the MAC addresses and sends the packet straight out of `core`. The packet never enters eUPF's network stack.
- **`nat`**: the packet arrives on `core` and leaves on `core` towards its default gateway, Docker's 10.2.0.254. On the way out its source becomes 10.2.0.1.
- **The Docker host** forwards it to the internet and rewrites the source to the host's own address, as it does for all container traffic.

## 6. The reply, downlink

| Hop | Where | What the packet looks like |
|---|---|---|
| 7 | Docker host → `nat` | IP 142.251.13.139 → 10.2.0.1 |
| 8 | `nat` → eUPF | IP 142.251.13.139 → 10.45.0.2, destination restored by `nat` |
| 9 | `ran_net`: eUPF → gNB | Outer IP 10.1.0.3 → 10.1.0.2, UDP 2152, GTP-U TEID 1 (the gNB's). Inner: 142.251.13.139 → 10.45.0.2 |
| 10 | `ueransim`: `nr-gnb` → `nr-ue` → `uesimtun0` | IP 142.251.13.139 → 10.45.0.2, ICMP echo reply |

- **The Docker host** and **`nat`** undo their translations using their connection-tracking entries. `nat` then routes 10.45.0.2 through `ip route 10.45.0.0/16 via 10.2.0.3`, to eUPF.
- **eUPF**: the XDP program on `core` finds the downlink PDR for 10.45.0.2. As its FAR says, it adds an outer IP/UDP/GTP-U header addressed to the gNB, with the gNB's TEID, and sends the packet out of `ran`.
- **`nr-gnb`** matches the TEID to the UE's session and passes the inner packet over the simulated radio. **`nr-ue`** writes it into `uesimtun0`, where ping receives it.

eUPF's counters show the traffic:

```bash
docker compose exec eupf wget -qO- http://127.0.0.1:8080/api/v1/xdp_stats
docker compose exec eupf wget -qO- http://127.0.0.1:8080/api/v1/packet_stats
```

In `xdp_stats`, `redirect` counts packets eUPF forwarded itself and `pass` the ones it handed to the kernel: ARP, PFCP, and anything that does not belong to a session. After the four pings you will usually see 7 redirects rather than 8. That is because the first packet in one direction met an unknown next-hop MAC address and went through the kernel instead (see the `rp_filter` step in [How the lab is built](02-build-and-startup.md#start-eupfstartsh)). In `packet_stats`, `rx_gtp_pdu` counts the GTP-U packets from the gNB.

## Address translations at a glance

| Traffic | Translated by | Original | Translated to |
|---|---|---|---|
| N2, gNB → AMF | `nat` (DNAT) | destination 10.1.0.1:38412 | 10.2.0.5:38412 |
| N2, gNB → AMF | `nat` (masquerade) | source 10.1.0.2 | 10.2.0.1 |
| N6, UE → internet | `nat` (masquerade) | source 10.45.0.x | 10.2.0.1 |
| N6, UE → internet | Docker on the host | source 10.2.0.1 | the host's address |

N3 (GTP-U) and N4 (PFCP) are never translated: the gNB and eUPF share `ran_net`, and the SMF and eUPF share `core_net`. That matters because NGAP and PFCP messages carry IP addresses inside them, which NAT does not rewrite.
