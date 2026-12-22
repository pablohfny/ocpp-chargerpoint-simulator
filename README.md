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
  `Referer`) is another host are refused, unless they carry a bearer header. A
  reverse proxy must therefore pass the original `Host` through.
- Failed logins are limited per address. A valid credential always succeeds.
  After 10 failures in a minute the address is tarpitted: each of its
  authentication attempts, right or wrong, waits its turn and then 1 s before
  being checked, so guessing is held to about one attempt per second and a wrong
  one still gets `401`. Whoever shares the address is slowed, not refused,
  unless 10 attempts from it (200 overall) are already waiting; further ones get
  `429` unchecked. OCPI receiver routes keep their own count under the same
  rules. Behind a proxy set `SIM_TRUST_PROXY=true`, or everyone shares one
  address.
- Field lengths follow OCPP 1.6 (idTag 20, info and vendorErrorCode 50, key 50,
  value 500, vendor and model 20), for API requests (`400`) and CSMS calls
  (CALLERROR `PropertyConstraintViolation`). Frames from the CSMS are limited to
  64 KiB.
- Buffers have byte budgets: logged frames are cut at 8 KiB and marked, each
  charger log holds 1 MiB and the event replay buffer 8 MiB.
- OCPI pushes are limited to 1 MiB (`413`). The event log rotates at 16 MiB and
  keeps one older file.
- In fleet mode `connection.lastError` is only a category: `unreachable`,
  `refused`, `tls`, `auth-rejected`, `timeout` or `protocol`. The detail is in
  the process log.
- Deleting a charger ends its event streams and drops its buffered events.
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

## Persistence

`fleet.json` keeps each charger's id, connector count, OCPP password, vendor,
model, `autoConnect`, the charging profiles, and the simulation settings changed
through either API. Transactions, connector state and OCPP configuration keys
are not kept. When `CLIENT_ID` changes, the previous default charger stays as an
ordinary charger; delete it if it is not wanted.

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

Actions that do not fit the connector's state are refused and change nothing.
`stop` and `set-status` to `Finishing` without a transaction answer `409
NO_ACTIVE_TRANSACTION`; `available` and `unavailable` while a transaction is
open answer `409 TRANSACTION_ACTIVE`; the other refusals are `400`.

`unplug` under a transaction follows the OCPP keys (set them with
`ocpp-config`). `StopTransactionOnEVSideDisconnect` (default `true`) ends it
with reason `EVDisconnected`; when `false` the connector waits in `SuspendedEV`
and `plug` resumes the charge. `UnlockConnectorOnEVSideDisconnect` (default
`true`) releases the cable; when `false` it stays plugged, the connector stays
`Finishing`, and a second `unplug` frees it. `clear-fault` during a transaction
returns to the status the fault interrupted. A connector's `evDisconnected` is
true while the car is gone, even with the cable still locked in.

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

- `GET`, `PUT /chargers/{id}/simulation`: a partial body changes only its
  fields.
- `GET`, `PUT /chargers/{id}/ocpp-config`: list keys, or set one with
  `{"key":"HeartbeatInterval","value":"60"}`.

| Setting | Effect |
|---|---|
| `manualMode` | Charging is driven step by step with `set-status`, `send-meter` and `stop-transaction`. |
| `delays.*Ms` | `bootNotification`, `authorization`, `startTransaction`, `stopTransaction`, `statusNotification`, `heartbeat`, `meterValues`: hold that call back before sending it. `remoteStart`, `remoteStop`: wait before answering. |
| `failureRates.*FailureRate` | Probability (0 to 1) that the `Authorize`, `StartTransaction`, `StopTransaction`, `MeterValues` or `Heartbeat` call is lost: it is never sent. |
| `errorInjection` | With `enabled`, each CSMS call may get CALLERROR `InternalError`, `NotImplemented` or `NotSupported`, no answer (`messageTimeoutRate`) or a broken frame (`malformedMessageRate`) instead of being executed. |
| `chargingBehavior.meterIncrementIntervalSec` | How often `meterStepWh` is added when no `powerKW` is set (default 10). |
| `chargingBehavior.evDisconnectProbability` | Chance at each meter sample that the car leaves: StopTransaction with reason `EVDisconnected`. |
| `transaction.*` | `meterStepWh`, `startSOC`, `finalSOC`, `finalSOCBehavior`, `stopDelaySec`, `preparingDurationSec`. |

### Scenarios

`GET /scenarios` lists them with their parameters.
`POST /chargers/{id}/scenarios/{name}` takes an optional JSON object of
parameters and answers `{"scenario":"...","status":"applied"|"armed"}`.

| Name | Parameters (default) | Effect |
|---|---|---|
| `drop-connection` | `seconds` (10) | Close without a handshake, stay offline, reconnect. |
| `drop-during-charge` | `seconds` (10), `afterSeconds` (0), `connectorId` (1) | Same, while the connector charges; armed until it does. |
| `no-response` | `action` (any), `count` (1) | Ignore the next CSMS calls. |
| `reject-next` | `action` (either), `count` (1) | Answer the next remote start or stop `Rejected`. |
| `slow-response` | `delayMs` (10000), `action`, `count` (1) | Handle the next calls late. |
| `meter-stall` | `seconds` (60), `connectorId` (0 = all) | The meter register stops advancing. |
| `power-loss` | `seconds` (10) | Abrupt disconnect; on return Boot, Status, then StopTransaction with reason `PowerLoss`. |

```sh
curl -sH "$AUTH" -X POST $SIM/chargers/SIM001/scenarios/power-loss -d '{"seconds":30}'
```

### OCPP triggers and logs

- `POST /chargers/{id}/ocpp/trigger/` + `boot-notification`,
  `status-notification`, `meter-values`, `heartbeat`, `authorize`,
  `start-transaction`.
- `GET /chargers/{id}/logs?afterSeq=0&limit=100`: messages with an increasing
  `seq`, direction, action, message id, timestamp and raw frame. The last 1000
  are kept. `DELETE` clears them.
- `GET /chargers/{id}/logs/export`: the whole buffer as a JSON Lines download.

```sh
curl -sH "$AUTH" "$SIM/chargers/SIM001/logs?afterSeq=0&limit=20"
```

### Events

`GET /events` (all) and `GET /chargers/{id}/events` are server-sent event
streams with `charger.created`, `charger.deleted`, `charger.state` (full
snapshot on change) and `ocpp.message`. Send `Last-Event-ID` to resume from the
in-memory buffer of 2000 events. A comment is sent every 15 s. A subscriber that
falls behind is disconnected and can resume. At most 64 streams are open at
once, 16 per charger; beyond that the answer is `429`.

```sh
curl -NH "$AUTH" $SIM/events
```

## API v1

`/api/v1/**` keeps its paths and payloads and acts on the default charger. It
returns `404` when there is none.

## OCPI partner simulator

Full mode only. Each partner plays an eMSP or payment terminal against a CPO.
All paths below are under `/ocpi/api/partners/{slug}` and need the control API
authentication.

| Method and path | Meaning |
|---|---|
| `POST /handshake/versions` | `GET <ocpiBaseUrl>/ocpi/versions` with the current token, pick 2.2.1, read its details. Returns `{versions, endpoints}`. |
| `POST /handshake/register` | Body `{tokenA}`. Posts our credentials (role EMSP, a new token B), stores token C. Returns `{status:"registered", endpoints}`. |
| `PUT /handshake/register` | Credentials update: new B and C. Returns `{status:"updated", endpoints}`. |
| `DELETE /handshake` | Credentials delete. Returns `{status:"unregistered", endpoints:[]}`. |
| `POST /pull/{module}` | `locations`, `tariffs`, `sessions` or `cdrs`; optional `{dateFrom, dateTo, limit}` (RFC 3339, limit up to 100). Follows up to 5 pages. Returns `{module, count, pages, truncated, items}`. |
| `POST /reveal-tokens` | `{slug, tokenToCallUs, tokenExpected}` in full, `Cache-Control: no-store`. |

Errors: `400 TOKEN_REQUIRED`, `404 PARTNER_NOT_FOUND` or `UNKNOWN_MODULE`,
`409 HANDSHAKE_REQUIRED` or `NOT_REGISTERED`, `502 OCPI_ERROR` when the platform
refuses or cannot be reached.

Partner responses show tokens masked (`****` and the last four characters). On
`PUT`, an empty or masked token keeps the stored one. `tokenExpected` may be
left out on creation. Changing `ocpiBaseUrl` forgets the handshake. Partners
have two more fields: `sendRawToken` (default false: `Authorization: Token
<base64(token)>`) and the read-only `handshake` (`registered`, `version`,
`registeredAt`, `cpoCountryCode`, `cpoPartyId`, `versions`, `endpoints`).

The platform calls back `GET /ocpi/p/{slug}/versions`,
`GET /ocpi/p/{slug}/2.2.1` and the receivers under
`/ocpi/p/{slug}/receiver/2.2.1/`, authenticated with token B, base64 encoded or
not. `publicBaseUrl` must be reachable from the platform; some reject a host
without a top-level domain such as `localhost`.

Outbound calls time out after 20 s, follow no redirects and read at most 2 MiB.
Private hosts are allowed because the operator configures them.

## OCPP notes

- One outstanding CALL per connection; calls time out after 30 s.
- Keepalive pings every 30 s; reconnection is endless with capped exponential
  backoff. BootNotification and StatusNotification are resent on each
  connection. StartTransaction, StopTransaction and MeterValues produced while
  offline are queued.
- One Reset waits at a time; another one meanwhile is `Rejected`.
- A `Pending` or `Rejected` BootNotification is reported but does not hold back
  other messages.
- MeterValues carry an ISO 8601 timestamp and string values with `measurand`,
  `unit`, `context` and `location`. `Power.Active.Import` is included when the
  connector has a `powerKW`.
