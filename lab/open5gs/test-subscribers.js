// Test subscribers with IMSIs 999700000000101 to 999700000000120.
// mongodb.sh runs this on every database start. test-subscribers.sh runs it on demand.
// All but 119 share the lab UE's K and OPc, so one nr-ue command can start a UE for each.

const LAB_K = "465B5CE8B199B49FAA5F0A2EE238A6BC";
const LAB_OPC = "E8ED289DEBA952E4283B54E88E6183CA";

// Open5GS bitrate units: 0 bps, 1 Kbps, 2 Mbps, 3 Gbps.
const bitrate = (down, up = down, unit = 2) => ({ downlink: { value: down, unit }, uplink: { value: up, unit } });
const ONE_GBPS = bitrate(1, 1, 3);

// type: 1 IPv4, 2 IPv6, 3 IPv4v6. qi: 5QI. arp: ARP priority, 1 is the highest.
// capability and vulnerability: pre-emption, 1 disabled, 2 enabled.
function session(name, { type = 3, qi = 9, arp = 8, capability = 1, vulnerability = 2, ambr = ONE_GBPS, ip } = {}) {
  const s = {
    name,
    type,
    qos: { index: qi, arp: { priority_level: arp, pre_emption_capability: capability, pre_emption_vulnerability: vulnerability } },
    ambr,
    pcc_rule: [],
    _id: new ObjectId(),
  };
  if (ip) s.ue = { ipv4: ip };
  return s;
}

function slice(sst, sessions, { sd, isDefault = true } = {}) {
  const s = { sst, default_indicator: isDefault, session: sessions, _id: new ObjectId() };
  if (sd) s.sd = sd;
  return s;
}

const internet = (options) => [slice(1, [session("internet", options)])];
const limited = (down, up = down) => ({ ambr: bitrate(down, up), slices: internet({ ambr: bitrate(down, up) }) });

// IMSI suffix, description, and what differs from the defaults of open5gs-dbctl add.
const profiles = [
  [101, "Defaults of open5gs-dbctl add: IPv4v6, 1 Gbps, 5QI 9, ARP 8", {}],
  [102, "IPv4 session only", { slices: internet({ type: 1 }) }],
  [103, "100 Mbps", limited(100)],
  [104, "10 Mbps", limited(10)],
  [105, "1 Mbps", limited(1)],
  [106, "50 Mbps down, 5 Mbps up", limited(50, 5)],
  [107, "5QI 8, ARP 7", { slices: internet({ qi: 8, arp: 7 }) }],
  [108, "5QI 7, ARP 5, may pre-empt others, cannot be pre-empted", { slices: internet({ qi: 7, arp: 5, capability: 2, vulnerability: 1 }) }],
  [109, "5QI 6, ARP 3", { slices: internet({ qi: 6, arp: 3 }) }],
  [110, "Static IPv4 address 10.45.1.110", { slices: internet({ ip: "10.45.1.110" }) }],
  [111, "Static IPv4 address 10.45.1.111, IPv4 session only", { slices: internet({ type: 1, ip: "10.45.1.111" }) }],
  [112, "Second DNN ims, with 5QI 5 and ARP 1", { slices: [slice(1, [session("internet"), session("ims", { qi: 5, arp: 1 })])] }],
  [113, "Extra slices SST 2 and SST 1 with SD 000001, which the lab's AMF does not serve", {
    slices: [
      slice(1, [session("internet")]),
      slice(2, [session("internet")], { isDefault: false }),
      slice(1, [session("internet")], { sd: "000001", isDefault: false }),
    ],
  }],
  [114, "Barred: all packet services (Subscriber-Status 1, ODB 0)", { status: 1, odb: 0 }],
  [115, "Two MSISDNs and an IMEISV", { msisdn: ["99970000115", "99970000215"], imeisv: ["4370816125816151"] }],
  // There is no subscriber without any slice the AMF serves: UERANSIM 3.3.0's nr-ue aborts on the
  // registration reject it gets, and takes every UE in the same process with it.
  [116, "Edge case: IPv6 session only", { slices: internet({ type: 2 }) }],
  [117, "Edge case: DNN ims only", { slices: [slice(1, [session("ims")])] }],
  [118, "Edge case: AMF field 0000, without the bit that 5G authentication requires", { amf: "0000" }],
  [119, "Edge case: its own K and OPc", { k: "0123456789ABCDEF0123456789ABCDEF", opc: "FEDCBA9876543210FEDCBA9876543210" }],
  [120, "Edge case: static IPv4 address 10.46.0.120, outside the SMF's pools and the lab's routes", { slices: internet({ ip: "10.46.0.120" }) }],
];

function subscriber(n, { k = LAB_K, opc = LAB_OPC, amf = "8000", slices = internet(), ambr = ONE_GBPS, msisdn = [`99970000${n}`], imeisv = [], status = 0, odb = 0 }) {
  return {
    schema_version: 1,
    imsi: `999700000000${n}`,
    msisdn,
    imeisv,
    mme_host: [],
    mm_realm: [],
    purge_flag: [],
    slice: slices,
    security: { k, op: null, opc, amf },
    ambr,
    access_restriction_data: 32,
    network_access_mode: 0,
    subscriber_status: status,
    operator_determined_barring: odb,
    subscribed_rau_tau_timer: 12,
    __v: 0,
  };
}

const removed = db.subscribers.deleteMany({ imsi: { $gte: "999700000000101", $lte: "999700000000120" } }).deletedCount;
if (process.env.MODE === "remove") {
  print(`Removed ${removed} test subscribers.`);
  quit();
}

const docs = profiles.map(([n, , settings]) => subscriber(n, settings));
db.subscribers.insertMany(docs);
print(`Added ${docs.length} test subscribers${removed ? `, replacing ${removed} earlier copies` : ""}:\n`);
docs.forEach((doc, i) => print(`${doc.imsi}  ${doc.msisdn.join(",").padEnd(23)}  ${profiles[i][1]}`));
print("\nStart a UE for each: docker compose exec ueransim nr-ue -c config/ue.yaml -i imsi-999700000000101 -n 20");
