# 5G basics for this lab

This page covers the parts of a 5G network that the lab emulates and the terms the other pages use. It stays at the level you need here. The full references are the 3GPP specifications: TS 23.501 (architecture) and TS 23.502 (procedures).

## The parts of a mobile network

A 5G standalone (SA) network has four parts:

- **UE** (user equipment): the phone or modem. Its SIM holds the subscriber's identity and secret key.
- **RAN** (radio access network): the base stations. A 5G base station is a **gNB**.
- **Core** (5GC): the functions that authenticate subscribers, track them, set up data sessions and forward their traffic.
- **DN** (data network): where the user's traffic goes, usually the internet.

How they map onto the lab:

| Part | Container | Software |
|---|---|---|
| UE and gNB | `ueransim` | UERANSIM's `nr-ue` and `nr-gnb` |
| Transport between the radio site and the core site | `nat` | Linux routing and iptables |
| Core, control plane | `amf`, `smf`, `nrf`, `scp`, `ausf`, `udm`, `udr`, `pcf`, `nssf`, `bsf` | Open5GS network functions, one per container |
| Subscriber database | `mongodb`, `webui` | MongoDB, and Open5GS's WebUI for editing subscribers |
| Core, user plane | `eupf` | eUPF |
| Data network | the internet, reached through `nat` | |

In a real network the base stations and the core are in different places, connected through the operator's transport network. The lab keeps that separation: `ueransim` and the core are on different Docker networks, and the gNB's signalling has to pass through `nat` to reach the core.

## Control plane and user plane

The core handles two kinds of traffic:

- The **control plane** is signalling: "who are you", "prove it", "give me a data session", "I moved to another cell". Many small network functions handle it.
- The **user plane** is the subscriber's own packets: web pages, video, pings. One function handles it, the **UPF** (user plane function), which is built for throughput.

The control plane programs the user plane: the SMF tells the UPF which packets belong to which subscriber and where to send them. Because the two talk over a standard protocol (PFCP), the UPF can come from a different vendor than the rest of the core. That is what this lab does: Open5GS provides the control plane, and eUPF replaces Open5GS's own UPF.

## Network functions in this lab

Each network function (NF) is a separate program, and each runs in its own container, named after the NF in lower case: the AMF in `amf`, the SMF in `smf`, and so on. The UPF is the `eupf` container.

| NF | Full name | What it does here |
|---|---|---|
| AMF | Access and Mobility Management Function | The core's front door. Terminates the gNB's signalling connection and the UE's NAS signalling, runs registration, triggers authentication, and passes session requests to the SMF. |
| SMF | Session Management Function | Sets up data sessions: picks the UE's IP address, gets the session policy from the PCF, and installs forwarding rules in the UPF over PFCP. |
| UPF | User Plane Function | Moves the UE's packets between the GTP-U tunnel from the gNB and the data network. Here this is eUPF. |
| AUSF | Authentication Server Function | Runs the authentication exchange for the AMF. |
| UDM | Unified Data Management | Generates the authentication challenge from the subscriber's key and serves subscription data. |
| UDR | Unified Data Repository | The database front end. In Open5GS it reads and writes MongoDB. |
| PCF | Policy Control Function | Decides policy, such as the bitrates a session gets, from the subscription. |
| NRF | Network Repository Function | The registry. Every NF registers here and looks up the others here. |
| SCP | Service Communication Proxy | Forwards requests between NFs, so that an NF does not need to know where the others are. |
| NSSF | Network Slice Selection Function | Chooses the network slice for a UE. |
| BSF | Binding Support Function | Remembers which PCF serves which session. |

The `open5gs` package also installs the 4G core functions (MME, HSS, PCRF, SGW-C, SGW-U), a SEPP (used between operators for roaming) and Open5GS's own UPF. They are in every network function's image, but no container runs them.

## Interfaces and protocols

3GPP names each link between two parts with a reference point (N1, N2, ...). These are the ones in this lab:

| Name | Between | Protocol | Port | Where in the lab |
|---|---|---|---|---|
| Uu | UE and gNB | Radio protocols (RRC and below) | | Simulated by UERANSIM as UDP messages on 127.0.0.1 |
| N1 | UE and AMF | NAS | | Carried inside N2 messages |
| N2 | gNB and AMF | NGAP over SCTP | 38412 | `ueransim` → `nat` → `amf` |
| N3 | gNB and UPF | GTP-U over UDP | 2152 | `ueransim` ↔ `eupf`, on ran_net |
| N4 | SMF and UPF | PFCP over UDP | 8805 | `smf` ↔ `eupf`, on core_net |
| N6 | UPF and data network | Plain IP | | `eupf` ↔ `nat` ↔ internet |
| SBI | Between core NFs | HTTP/2 with JSON (REST) | 7777 | Between the NF containers on core_net, through `scp` |

Notes on the protocols:

- **SCTP** is a transport protocol like TCP, but it delivers whole messages and can carry several independent streams on one connection (an "association"). NGAP requires it.
- **NAS** (non-access stratum) is the UE's own conversation with the core: registration, authentication, session requests. The gNB forwards NAS messages without reading them. After the security setup they are integrity-protected. In this lab they are not encrypted (the AMF prefers the null cipher, NEA0), so Wireshark can read them.
- **GTP-U** wraps each user packet in an outer IP, UDP and GTP header. The GTP header carries a **TEID** (tunnel endpoint identifier), which tells the receiver which session the packet belongs to.
- **PFCP** carries the forwarding rules from the SMF to the UPF (see below).
- **SBI** (service-based interface) is how core NFs call each other: REST calls such as `POST /nausf-auth/v1/ue-authentications` to the AUSF.

## Identifiers and parameters

| Term | Meaning | Value in this lab |
|---|---|---|
| PLMN | Public land mobile network, the operator. Identified by MCC (country code) and MNC (network code). | 999/70, reserved for testing |
| SUPI / IMSI | The subscriber's permanent identity. Usually an IMSI: MCC, MNC, then the subscriber number. | `imsi-999700000000001` |
| SUCI | The SUPI as the UE sends it over the air, normally encrypted with the operator's public key | Protection scheme 0 (null): sent unencrypted |
| K | The subscriber's 128-bit secret key. Stored in the SIM and in the core, never transmitted. | `465B5CE8B199B49FAA5F0A2EE238A6BC` |
| OPc | An operator key, combined with K in the authentication algorithm. Also stored on both sides. | `E8ED289DEBA952E4283B54E88E6183CA` |
| SQN | Sequence number that stops an old authentication challenge from being replayed | Out of sync for a new subscriber, fixed automatically on first registration |
| TAC | Tracking area code: the area a cell belongs to | 1 |
| S-NSSAI | A network slice: SST (slice/service type) and an optional SD (slice differentiator) | SST 1 (eMBB, mobile broadband), no SD |
| DNN | Data network name, called APN in 4G: which network a session leads to | `internet` |
| UE IP pool | Addresses the SMF gives to UEs | 10.45.0.0/16, gateway 10.45.0.1 |
| QFI | QoS flow identifier. Marks which QoS flow a packet belongs to. | 1 |

## The three procedures

Running the lab triggers three procedures, in this order. [The call flow page](03-call-flow.md) walks through each one with this lab's addresses and logs.

1. **NG Setup**, when `nr-gnb` starts. The gNB opens an SCTP association to the AMF and announces its PLMN, tracking area and slices. The AMF accepts it if they match its own configuration.
2. **Registration**, when `nr-ue` starts. The UE asks to join the network and sends its SUCI. The AMF has the AUSF authenticate it. The AUSF gets a challenge from the UDM, which computes it from K and OPc read through the UDR. The UE and the network prove to each other that they know K (the 5G-AKA procedure). The AMF then switches on NAS security (Security Mode Command) and accepts the registration.
3. **PDU session establishment**, right after registration because `ue.yaml` asks for a session. The UE requests a data session to the DNN `internet`. The AMF passes the request to the SMF, which picks an IP address, gets policy from the PCF and programs the UPF. The AMF then tells the gNB to set up its end of the tunnel. Afterwards the UE has an IP address, and UERANSIM exposes it as the `uesimtun0` interface.

## How the UPF forwards packets

The SMF describes each session to the UPF as four kinds of rules (TS 29.244):

- **PDR** (packet detection rule): which packets belong to the session. For uplink, "GTP-U packets with TEID 1", plus the instruction to remove the GTP-U header. For downlink, "IP packets addressed to 10.45.0.2".
- **FAR** (forwarding action rule): what to do with matched packets. For uplink, "send to the data network". For downlink, "add a GTP-U header with the gNB's TEID and send to the gNB". A FAR can also buffer or drop.
- **QER** (QoS enforcement rule): open or closed gates and bitrate limits.
- **URR** (usage reporting rule): what to count (volume, time) and when to report it.

Every user packet goes through the same steps: find the matching PDR, then apply its QER, count it under its URR, and carry out its FAR.

## eUPF and XDP

Open5GS's own UPF, `open5gs-upfd`, forwards packets in a normal user-space program. Decapsulated packets go through a TUN device (`ogstun`) into the Linux network stack.

eUPF does the per-packet work inside the kernel with **eBPF**, small programs that the kernel checks for safety and then runs at hook points. eUPF attaches its program to the **XDP** hook (eXpress Data Path). XDP runs on each packet as soon as it arrives on an interface, before the normal network stack. The program looks up the session rules in eBPF maps, which are tables shared with user space. It rewrites the headers and sends the packet out of the right interface itself. The user-space part of eUPF, written in Go, talks PFCP with the SMF, writes the rules into those maps, and serves a REST API and Prometheus metrics.

XDP runs in one of two modes. In **native** mode it runs inside the network driver, which is fastest but needs driver support. In **generic** mode it runs in the kernel's common receive path and works with any interface. The lab uses generic mode on Docker's virtual Ethernet interfaces.

## What UERANSIM simulates

UERANSIM implements the UE and gNB protocols (RRC, NAS, NGAP, GTP-U) but not the radio itself. `nr-ue` and `nr-gnb` exchange their radio-layer messages as UDP packets, here on 127.0.0.1 inside the `ueransim` container.

- `nr-gnb` connects to the AMF over real SCTP and exchanges real GTP-U with the UPF.
- `nr-ue` registers and sets up PDU sessions. For each session it creates a TUN interface (`uesimtun0`, `uesimtun1`, ...). Packets sent into that interface travel through the gNB and the core like a phone's traffic.
- `nr-cli` sends commands to a running gNB or UE: show its status, deregister, release a session.
