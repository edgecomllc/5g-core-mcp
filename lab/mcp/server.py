import hmac
import os
import sys
from contextlib import contextmanager
from typing import Annotated, Any, Literal

import uvicorn
from bson import ObjectId
from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp.server.transport_security import TransportSecuritySettings
from mcp_types import ToolAnnotations
from pydantic import Field
from pymongo import MongoClient, ReturnDocument
from pymongo.errors import PyMongoError
from starlette.responses import PlainTextResponse

TOKEN = os.environ.get("MCP_TOKEN", "")
if not TOKEN:
    sys.exit("MCP_TOKEN is not set, see mcp/README.md")

subscribers = MongoClient(os.environ["MONGODB_URI"], serverSelectionTimeoutMS=5000).get_default_database().subscribers

server = MCPServer(
    "5g-lab",
    instructions=(
        "Manages the subscribers of the Open5GS 5G core in the 5G lab. A subscriber is identified by its IMSI. "
        "Changes apply from a UE's next registration. The database is empty after every restart of the mongodb container. "
        "The lab's default UE (ueransim/ue.yaml) has IMSI 999700000000001, "
        "K 465B5CE8B199B49FAA5F0A2EE238A6BC and OPc E8ED289DEBA952E4283B54E88E6183CA."
    ),
)

Imsi = Annotated[str, Field(pattern=r"^[0-9]{6,15}$", description="IMSI, digits only, for example 999700000000001")]
HEX32 = r"^[0-9A-Fa-f]{32}$"

ODB_VALUES = (
    "0 = All Packet Oriented Services Barred, "
    "1 = Roamer Access HPLMN-AP Barred, "
    "2 = Roamer Access to VPLMN-AP Barred, "
    "3 = Barring of all outgoing calls, "
    "4 = Barring of all outgoing international calls, "
    "5 = Barring of all outgoing international calls except those directed to the home PLMN country, "
    "6 = Barring of all outgoing inter-zonal calls, "
    "7 = Barring of all outgoing inter-zonal calls except those directed to the home PLMN country, "
    "8 = Barring of all outgoing international calls except those directed to the home PLMN country "
    "and Barring of all outgoing inter-zonal calls"
)


@contextmanager
def database():
    try:
        yield subscribers
    except PyMongoError as error:
        raise ToolError(f"Database error: {error}") from error


def jsonable(value: Any) -> Any:
    if isinstance(value, ObjectId):
        return str(value)
    if isinstance(value, dict):
        return {key: jsonable(item) for key, item in value.items()}
    if isinstance(value, list):
        return [jsonable(item) for item in value]
    return value


def not_found(imsi: str) -> ToolError:
    return ToolError(f"No subscriber with IMSI {imsi}")


@server.tool(annotations=ToolAnnotations(destructive_hint=False, open_world_hint=False))
def add_subscriber(
    imsi: Imsi,
    k: Annotated[str, Field(pattern=HEX32, description="Permanent key K, 32 hex digits")],
    opc: Annotated[str, Field(pattern=HEX32, description="OPc, 32 hex digits")],
    dnn: Annotated[str, Field(min_length=1, description="Data network name (APN) of the subscribed session")] = "internet",
    sst: Annotated[int, Field(ge=1, le=255, description="Slice/service type of the subscribed slice")] = 1,
    sd: Annotated[str | None, Field(pattern=r"^[0-9A-Fa-f]{6}$", description="Slice differentiator, 6 hex digits")] = None,
) -> dict[str, Any]:
    """Add a subscriber, with the same values as `open5gs-dbctl add` (`add_ue_with_slice` when sd is given).

    Defaults: one slice with one IPv4v6 session, 1 Gbps AMBR, AMF field 8000. A UE that the core rejected
    before the subscriber existed stops trying, so restart it after adding the subscriber.
    """
    bitrate = {"downlink": {"value": 1000000000, "unit": 0}, "uplink": {"value": 1000000000, "unit": 0}}
    session = {
        "name": dnn,
        "type": 3,
        "qos": {"index": 9, "arp": {"priority_level": 8, "pre_emption_capability": 1, "pre_emption_vulnerability": 2}},
        "ambr": bitrate,
        "pcc_rule": [],
        "_id": ObjectId(),
    }
    slice_ = {"sst": sst, "default_indicator": True, "session": [session], "_id": ObjectId()}
    if sd:
        slice_["sd"] = sd
    document = {
        "schema_version": 1,
        "imsi": imsi,
        "msisdn": [],
        "imeisv": [],
        "mme_host": [],
        "mm_realm": [],
        "purge_flag": [],
        "slice": [slice_],
        "security": {"k": k, "op": None, "opc": opc, "amf": "8000"},
        "ambr": bitrate,
        "access_restriction_data": 32,
        "network_access_mode": 0,
        "subscriber_status": 0,
        "operator_determined_barring": 0,
        "subscribed_rau_tau_timer": 12,
        "__v": 0,
    }
    with database() as db:
        if db.find_one({"imsi": imsi}, {"_id": 1}):
            raise ToolError(f"A subscriber with IMSI {imsi} already exists")
        db.insert_one(document)
    return jsonable(document)


@server.tool(annotations=ToolAnnotations(read_only_hint=True, open_world_hint=False))
def get_subscriber(imsi: Imsi) -> dict[str, Any]:
    """Show a subscriber's record as stored in the database: keys, slices, sessions, bitrates and status."""
    with database() as db:
        document = db.find_one({"imsi": imsi})
    if document is None:
        raise not_found(imsi)
    return jsonable(document)


@server.tool(annotations=ToolAnnotations(destructive_hint=False, idempotent_hint=True, open_world_hint=False))
def set_subscriber_status(
    imsi: Imsi,
    subscriber_status: Annotated[
        Literal[0, 1], Field(description="Subscriber-Status: 0 = SERVICE_GRANTED, 1 = OPERATOR_DETERMINED_BARRING")
    ],
    operator_determined_barring: Annotated[
        int, Field(ge=0, le=8, description=f"Operator-Determined-Barring: {ODB_VALUES}")
    ] = 0,
) -> dict[str, Any]:
    """Change a subscriber's Subscriber-Status and Operator-Determined-Barring (TS 29.272 7.3.29 and 7.3.30).

    Does the same as `open5gs-dbctl subscriber_status`. Only Open5GS's 4G HSS uses these values: the 5G core
    ignores them, so in this 5G standalone lab a barred subscriber can still register and get a PDU session.
    """
    with database() as db:
        document = db.find_one_and_update(
            {"imsi": imsi},
            {"$set": {"subscriber_status": subscriber_status, "operator_determined_barring": operator_determined_barring}},
            return_document=ReturnDocument.AFTER,
        )
    if document is None:
        raise not_found(imsi)
    return jsonable(document)


@server.tool(annotations=ToolAnnotations(destructive_hint=True, open_world_hint=False))
def delete_subscriber(imsi: Imsi) -> dict[str, Any]:
    """Delete a subscriber. A registered UE keeps its sessions, but its next registration is rejected."""
    with database() as db:
        deleted = db.delete_many({"imsi": imsi}).deleted_count
    if not deleted:
        raise not_found(imsi)
    return {"deleted": imsi}


class RequireToken:
    def __init__(self, app):
        self.app = app
        self.expected = f"Bearer {TOKEN}".encode()

    async def __call__(self, scope, receive, send):
        if scope["type"] == "http":
            supplied = dict(scope["headers"]).get(b"authorization", b"")
            if not hmac.compare_digest(supplied, self.expected):
                response = PlainTextResponse("Missing or wrong bearer token\n", status_code=401)
                await response(scope, receive, send)
                return
        await self.app(scope, receive, send)


app = server.streamable_http_app(
    stateless_http=True,
    json_response=True,
    # Host header checks protect servers on localhost against DNS rebinding. This one is reached through
    # the host's network address and protected by the token.
    transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False),
)
uvicorn.run(RequireToken(app), host="0.0.0.0", port=8000)
