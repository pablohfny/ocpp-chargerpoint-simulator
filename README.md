# OCPP 1.6-J charge point simulator

Simulates one or many EV chargers that talk OCPP 1.6-J to a central system
(CSMS). It has an HTTP control API, a server-sent event stream, a small web
cockpit and an OCPI 2.2.1 partner simulator.

## Quick start

```sh
go run . --serverAddr localhost:3001 --clientId virtual
```

Open http://localhost:8080. The charger connects to `ws://localhost:3001/virtual`
and keeps retrying if the CSMS is not there yet.

`make build` builds the binary and `make test` runs vet and the race detector.

With Docker, the server must listen beyond the container's loopback, which
requires authentication:

```sh
docker build -t ocpp-simulator .
docker run -p 8080:8080 \
  -e SERVER_ADDR=wss://csms.example.com \
  -e SIM_BIND_ADDR=0.0.0.0 \
  -e SIM_USER=admin -e SIM_PASS="$SIM_PASS" \
  -v simulator-data:/app/data ocpp-simulator
```

The container runs as uid 10001. A volume created by an earlier root image must
be re-owned once: `chown -R 10001:10001` on its contents.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `SERVER_ADDR` (`--serverAddr`) | `localhost:3001` | CSMS address: `ws://` or `wss://` URL with an optional path prefix, or `host:port` (means `ws://`). The charger id is appended as the last path segment. |
| `CLIENT_ID` (`--clientId`) | `virtual` | Default charger. In fleet mode there is none unless this is set. |
| `HTTP_PORT` (`--httpPort`) | `8080` | HTTP port. |
| `SIM_BIND_ADDR` | `127.0.0.1` | HTTP listen address. |
| `SIM_MODE` | `full` | `full` or `fleet`. |
| `SIM_MAX_CHARGERS` | `50` | Cap on chargers. |
| `SIM_USER`, `SIM_PASS` | empty | Basic auth for people. Set both; password of 12+ characters. |
| `SIM_API_TOKEN` | empty | Bearer token for services, 32+ characters. Mandatory in fleet mode. |
| `SIM_TRUST_PROXY` | `false` | Rate limit by the last `X-Forwarded-For` entry. |
| `OCPP_ALLOW_PLAINTEXT_AUTH` | `false` | Send OCPP passwords over `ws://` to non-loopback hosts. Private networks only. |
| `SIM_DATA_DIR` | dir of `OCPI_SIM_DATA` | Where `fleet.json` lives. |
| `OCPI_SIM_DATA` | `./data/ocpi-partners.json` | OCPI partner profiles; the event log sits next to it. |
| `SIM_SETTINGS_FILE` | `./data/settings.json` | Settings edited in the UI. |
| `OCPI_SIM_BASE_URL` | `http://localhost:3030` | Platform the OCPI partners command. |
| `OCPI_SIM_PUBLIC_URL` | `http://localhost:<port>` | Public URL of this simulator. |
| `OCPI_SIM_DEFAULT_LOCATION`, `_EVSE`, `_CONNECTOR` | empty, empty, `1` | Form defaults. |
| `BATTERY_CAPACITY_KWH` | `60` | Virtual battery size. |

## Modes

- `full`: web cockpit, `/api/v1`, `/api/v2`, the OCPI partner simulator
  (`/ocpi/**`), settings and pipeline routes.
- `fleet`: for hosting behind another backend. No UI, no `/ocpi/**`, no
  `/api/v1/settings` or pipeline, no Basic auth. Only the bearer token works.

## Security model

- The server listens on loopback by default. It refuses to start on any other
  address without authentication, or with a short password or token. There is
  no override.
- Without authentication, only loopback `Host` names are served, which blocks
  DNS rebinding. OCPI receiver routes are exempt because they check their own
  token.
- There are no CORS headers. State-changing requests whose `Origin` (or
  `Referer`) is another host are refused, except with a valid bearer token. A
  reverse proxy must therefore pass the original `Host` through.
- Ten failed logins per minute from one address yield `429` for that address.
- `GET /health` is open and returns only `{"status":"ok"}`.
- TLS is not terminated here. Put a reverse proxy in front for anything that is
  not on the same machine.
- OCPP Security Profile 1: a charger password is sent as HTTP Basic (user =
  charger id) on the WebSocket upgrade. It is refused over `ws://` to
  non-loopback hosts unless `OCPP_ALLOW_PLAINTEXT_AUTH=true`. The API never
  returns it.
- `fleet.json`, partner profiles, settings and the OCPI event log are written
  with mode 0600. `fleet.json` and the partner profiles hold secrets in clear
  text, so protect the data directory.
- In full mode the partner API returns partner tokens to authenticated users and
  the simulator makes HTTP calls to the URLs configured there. Do not give
  access to people who should not have either.
- `/legacy` still needs inline scripts and has a looser CSP.

## Persistence

`fleet.json` keeps each charger's id, connector count, OCPP password, vendor,
model, `autoConnect`, and the simulation and charging settings changed through
`/api/v2`. Transactions, connector state and OCPP configuration keys are not
kept, nor are settings changed through `/api/v1`. Changing `CLIENT_ID` removes
the previous default charger.

## API v2

All requests need authentication when it is configured. Bodies are JSON, at most
1 MiB, and unknown fields are rejected. Errors are
`{"error":{"code":"...","message":"..."}}`.

```sh
export SIM=http://localhost:8080/api/v2
export AUTH="Authorization: Bearer $SIM_API_TOKEN"
```

### Chargers

| Method and path | Meaning |
|---|---|
| `GET /info` | Version, mode, limits, auth kinds. |
| `GET /health` | Connection state of every charger. |
| `GET /chargers` | List full snapshots. |
| `POST /chargers` | Create: `{id, connectors?, ocppPassword?, vendor?, model?, autoConnect?}`. |
| `GET /chargers/{id}` | Snapshot. |
| `PATCH /chargers/{id}` | `{ocppPassword}`; empty removes it. Reconnects. |
| `DELETE /chargers/{id}` | Stop, disconnect and forget. The default charger cannot be deleted. |
| `POST /chargers/{id}/connect`, `disconnect`, `boot`, `heartbeat`, `reset` | Station actions. |

`id` is 1 to 30 letters or digits. A charger has 1 to 4 connectors (default 2).
`lastActivityAt` moves on state-changing API calls and on CSMS calls other than
heartbeat triggers.

```sh
curl -sH "$AUTH" $SIM/chargers -d '{"id":"SIM001","connectors":2}'
curl -sH "$AUTH" $SIM/chargers/SIM001
curl -sH "$AUTH" -X DELETE $SIM/chargers/SIM001
```

### Connectors

`POST /chargers/{id}/connectors/{n}/{action}` with `plug`, `unplug`,
`preparing`, `start`, `stop`, `authorize`, `fault`, `clear-fault`,
`unavailable`, `available`, `reserve`, `cancel-reservation`, `suspend-ev`,
`suspend-evse`, `resume`, `set-status`, `send-meter`, `stop-transaction`.
`GET` and `DELETE /chargers/{id}/connectors/{n}/meter-queue` read and flush the
manual-mode queue.

```sh
curl -sH "$AUTH" -X POST $SIM/chargers/SIM001/connectors/1/plug
curl -sH "$AUTH" $SIM/chargers/SIM001/connectors/1/fault -d '{"errorCode":"GroundFailure"}'
```

### How a charge evolves

`GET` and `PUT /chargers/{id}/connectors/{n}/charging`. Only the fields sent
change, also while charging. Zero clears a field (`startSoc` excepted).

| Field | Meaning |
|---|---|
| `powerKW` | Charging power. Unset: `meterStepWh` is added every 10 s. |
| `startSoc`, `targetSoc` | Initial SoC and the SoC that ends the charge. |
| `pauseAtSoc` | Switch to `SuspendedEV` once, at this SoC. Use `resume` to continue. |
| `meterIntervalSec` | Seconds between MeterValues. |
| `batteryCapacityKWh` | Battery size for this connector. |

```sh
curl -sH "$AUTH" -X PUT $SIM/chargers/SIM001/connectors/1/charging \
  -d '{"powerKW":50,"startSoc":20,"targetSoc":80,"meterIntervalSec":10}'
```

### Simulation and OCPP configuration

- `GET`, `PUT /chargers/{id}/simulation`: manual mode, delays, failure rates,
  error injection, transaction settings. A partial body changes only its fields.
  Of the delays only `remoteStartDelayMs` has an effect today; failure rates,
  error injection and `chargingBehavior` are stored but not applied.
- `GET`, `PUT /chargers/{id}/ocpp-config`: list keys, or set one with
  `{"key":"HeartbeatInterval","value":"60"}`.

### OCPP triggers and logs

- `POST /chargers/{id}/ocpp/trigger/` + `boot-notification`,
  `status-notification`, `meter-values`, `heartbeat`, `authorize`,
  `start-transaction`.
- `GET /chargers/{id}/logs?afterSeq=0&limit=100`: messages with an increasing
  `seq`, direction, action, message id, timestamp and raw frame. The last 1000
  are kept. `DELETE` clears them.

```sh
curl -sH "$AUTH" "$SIM/chargers/SIM001/logs?afterSeq=0&limit=20"
```

### Events

`GET /events` (all) and `GET /chargers/{id}/events` are server-sent event
streams with `charger.created`, `charger.deleted`, `charger.state` (full
snapshot on change) and `ocpp.message`. Send `Last-Event-ID` to resume from the
in-memory buffer of 2000 events. A comment is sent every 15 s. A subscriber that
falls behind is disconnected and can resume.

```sh
curl -NH "$AUTH" $SIM/events
```

## API v1

`/api/v1/**` keeps its paths and payloads and acts on the default charger. It
returns `404` when there is none.

## OCPP notes

- One outstanding CALL per connection; calls time out after 30 s.
- Keepalive pings every 30 s; reconnection is endless with capped exponential
  backoff. BootNotification and StatusNotification are resent on each
  connection. StartTransaction, StopTransaction and MeterValues produced while
  offline are queued.
- A `Pending` or `Rejected` BootNotification is reported but does not hold back
  other messages.
- MeterValues carry a Unix timestamp and numeric sample values, not the strings
  the specification asks for.
