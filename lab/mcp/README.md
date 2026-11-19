# mcp: managing subscribers from Cursor

An MCP server that lets Cursor, or any other MCP client, manage the core's subscribers. It runs as the optional container `mcp`, works on the same MongoDB database as the WebUI and `open5gs-dbctl`, and is reached over HTTP on port 8000 of the host that runs the lab.

| Tool | What it does |
|---|---|
| `add_subscriber` | Adds a subscriber from its IMSI, K and OPc. Optional: DNN (default `internet`), SST (default 1) and SD (default none). Writes the same record as `open5gs-dbctl add`, or `add_ue_with_slice` when an SD is given. |
| `get_subscriber` | Returns a subscriber's record as stored: keys, slice, session, bitrates and status. |
| `set_subscriber_status` | Sets Subscriber-Status (0 = service granted, 1 = operator determined barring) and Operator-Determined-Barring (0 to 8), like `open5gs-dbctl subscriber_status`. |
| `delete_subscriber` | Deletes a subscriber. |

How the core reacts:

- A new subscriber applies from the UE's next registration. A UE that was rejected because its subscriber did not exist stops trying, so start `nr-ue` again after adding it.
- After a delete, a registered UE keeps its PDU sessions. Its next registration fails with `FIVEG_SERVICES_NOT_ALLOWED`.
- Only Open5GS's 4G HSS reads the two status values. The 5G core ignores them, so in this lab a barred subscriber still registers and gets a PDU session.
- Like every subscriber, the ones added here are gone after a restart of `mongodb`.

## Start it

On the machine that runs the lab, in the directory with `docker-compose.yml`, create `.env` with a random token, then start the lab as usual:

```bash
printf 'COMPOSE_PROFILES=mcp\nMCP_TOKEN=%s\n' "$(openssl rand -hex 32)" > .env
chmod 600 .env
docker compose up -d --build --wait
```

Compose reads `.env` by itself. `COMPOSE_PROFILES=mcp` adds the `mcp` container to every `docker compose` command, so `restart` and `down` include it too. Without the profile the lab runs without it. `MCP_TOKEN` is the password that clients send. Without it the container stops with `MCP_TOKEN is not set`.

To change the token, edit `.env`, run `docker compose up -d mcp` and update the clients.

## Connect from Cursor

Add the server to Cursor's MCP settings: `~/.cursor/mcp.json` for all projects, or `.cursor/mcp.json` in one project.

```json
{
  "mcpServers": {
    "5g-lab": {
      "url": "http://10.1.18.11:8000/mcp",
      "headers": {
        "Authorization": "Bearer <MCP_TOKEN from .env>"
      }
    }
  }
}
```

`10.1.18.11` is `lab1`. For another host, use its address, or `localhost` on the host itself. `ssh lab1 cat 5g/.env` shows the token. Cursor then lists the four tools under **5g-lab**, and the agent can use them, for example when asked to "add the lab's default UE as a subscriber". The server tells it the default UE's IMSI, K and OPc.

## Check it without Cursor

```bash
export $(grep MCP_TOKEN .env)
curl -s http://localhost:8000/mcp \
  -H "Authorization: Bearer $MCP_TOKEN" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_subscriber","arguments":{"imsi":"999700000000001"}}}'
```

The answer is JSON-RPC: the record, or `"isError":true` with a message such as `No subscriber with IMSI 999700000000001`. `"method":"tools/list"` without `params` lists the tools with their parameters. A request without the right token gets `401`.

## Security

Anyone who can reach port 8000 and knows the token can add, change and delete subscribers. The token travels unencrypted, as plain HTTP, so it only protects against people who cannot watch the lab network. Keep `.env` out of version control.

## Updating the dependencies

`requirements.in` names the two direct dependencies, the MCP Python SDK and pymongo. `requirements.txt` is generated from it and pins every package they need, with the hashes of its files. After changing `requirements.in`, regenerate it in the same base image the Dockerfile uses (this takes several minutes), then rebuild:

```bash
docker run --rm -v "$PWD/mcp":/w -w /w "$(sed -n 's/^FROM //p' mcp/Dockerfile)" sh -c "pip install -q pip-tools \
  && pip-compile --quiet --generate-hashes --strip-extras --allow-unsafe --no-header -o requirements.txt requirements.in \
  && chown $(id -u):$(id -g) requirements.txt"
docker compose up -d --build --wait
```

How the image is built and what `server.py` does is in [How the lab is built](../docs/02-build-and-startup.md#mcp).
