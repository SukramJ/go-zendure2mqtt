# go-zendure2mqtt

[![Open your Home Assistant instance and add this add-on repository.](https://my.home-assistant.io/badges/supervisor_add_addon_repository.svg)](https://my.home-assistant.io/redirect/supervisor_add_addon_repository/?repository_url=https%3A%2F%2Fgithub.com%2FSukramJ%2Fgo-zendure2mqtt)

A small, dependency-light Go bridge that connects **Zendure** devices
(e.g. the SolarFlow 2400 AC) to a local **MQTT** broker, with **Home Assistant**
auto-discovery. It works **locally** over the device's on-board HTTP API
(the [zenSDK](https://github.com/Zendure/zenSDK) protocol) or via the **Zendure
cloud** — both feed the same normalised MQTT topic tree. Verified end-to-end
against a real SolarFlow 2400 AC.

Twin of [`go-daikin2mqtt`](https://github.com/SukramJ/go-daikin2mqtt) and
[`go-mtec2mqtt`](https://github.com/SukramJ/go-mtec2mqtt); shares their project
setup (pure Go, custom MQTT client, declarative catalog, distroless image).

## Features

- **Two transports, one pipeline** — `local` polls each device's HTTP API
  (`GET /properties/report`); `cloud` streams telemetry over a TLS MQTT session
  to the Zendure cloud broker. Both resolve through the same catalog/coordinator.
- **mqtt-smarthome 2.0 topics** — `zendure/status/…`, `zendure/set/…`,
  `zendure/connected`, `zendure/info` and the maintenance topics, with
  `{"val","ts","lc"}` status objects (see [MQTT topics](#mqtt-topics)).
- **Bidirectional** — `set` commands (from Home Assistant or anything else on
  the broker) are written back to the device, with an immediate re-read so the
  status reflects the change sub-second.
- **Declarative catalog** — [`zendure.yaml`](zendure.yaml) maps raw properties to
  topics/units/HA entities (offset/scale, English/German value maps); adding a
  property is a data change.
- **Home Assistant discovery** — sensors, numbers, selects and switches with
  `default_entity_id` (English, stable) and localized display names; **battery
  packs become their own sub-devices** with rich device-registry info.
- **Virtual charge/discharge switches** — synthetic HA switches that write a mode
  + power-limit property set and derive their state from the report.
- **evcc** — the shared evcc profile (with go-keba2mqtt and go-mtec2mqtt):
  battery and PV meter values in evcc's units and signs, the battery's soc
  and power limits, plus evcc's battery modes (`normal` / `holddischarge` /
  `charge` / `discharge`), behind `EVCC_ENABLE`. See
  [docs/evcc.md](docs/evcc.md).
- **Diagnostic web UI** — optional embedded dashboard (Home Assistant
  Ingress-friendly), the shared [go-bridgeui](https://github.com/SukramJ/go-bridgeui)
  module that the other go-*2mqtt bridges embed as well: health and
  per-unit reachability, recent problems, live values, battery packs, the evcc
  profile, the configuration, and a control list that writes through the same
  path as an MQTT `set` (operating-mode and flash-relevant settings ask
  first). Live updates over Server-Sent Events.
- **mDNS discovery** + a diagnostic CLI (`zendure2mqtt-util`).
- **Home Assistant add-on** — installable from this repo (see [addon/](addon/)).
- **Pure Go** — `gopkg.in/yaml.v3`, `golang.org/x/sync` and this family's own
  modules (go-mqtt, go-hamqtt, go-ha-catalog, go-bridgeui); `CGO_ENABLED=0`,
  static distroless image.

## Quickstart

```bash
make build              # → bin/zendure2mqtt, bin/zendure2mqtt-util
cp config-template.yaml config.yaml
# local mode: set MQTT_SERVER + LOCAL_DEVICES (SN + HOST)
# cloud mode: set CONNECTION: cloud + CLOUD_APP_TOKEN (from the Zendure app)
./bin/zendure2mqtt --config ./config.yaml
```

Or install the **Home Assistant add-on**: Settings → Apps → Install app →
⋮ → Repositories → add `https://github.com/SukramJ/go-zendure2mqtt` (formerly
Settings → Add-ons → Add-on Store), then install **go-zendure2mqtt**. See [addon/DOCS.md](addon/DOCS.md).

### Linux service

```bash
curl -sSfL https://raw.githubusercontent.com/SukramJ/go-zendure2mqtt/main/script/install.sh | sudo bash
```

To update, run the same command again. The new version is laid out beside the
running one and put in place at the end; when it does not start, the installer
puts the version before it back. That version stays in
`/opt/go-zendure2mqtt.bak.<time>`; older ones are removed.
`/etc/go-zendure2mqtt/config.yaml` is never touched.

The new version uses its own `zendure.yaml`. If you changed yours in
`/opt/go-zendure2mqtt`, the installer keeps it for good as
`/etc/go-zendure2mqtt/zendure.kept.<time>.yaml` and says so: carry your changes
over to the new file.

To go back to an older release, name it: `… | sudo bash -s -- 1.3.0`. Keep a
copy of `config.yaml` from before the update for that: an older release refuses
or ignores options it does not know. Send evcc's `normal` before you go back to
1.2.0 or older: those releases do not know the file with the unit's own settings.

### Docker

```bash
docker run -d --restart unless-stopped --name zendure2mqtt \
  -v /path/to/your/config:/config:ro \
  -v zendure2mqtt-data:/data \
  ghcr.io/sukramj/go-zendure2mqtt:latest
```

The configuration is `zendure2mqtt/config.yaml` in the first directory. The
volume keeps the way back from an evcc battery mode and the diagnostic reports
when the container is made anew.

## Transports

| | Local (`connection: local`) | Cloud (`connection: cloud`) |
|---|---|---|
| Reach | device IP on the LAN (`LOCAL_DEVICES`) | Zendure cloud (`CLOUD_APP_TOKEN`) |
| Telemetry | HTTP poll (`REFRESH`) | TLS MQTT stream |
| Control | `POST /properties/write` | MQTT publish |

> In the tests against a SolarFlow 2400 AC the Zendure cloud broker ended the
> session about every second (why is not verified), so cloud mode only
> trickles telemetry — **local mode is the
> recommended path.** The reconnect is hardened (event-driven, stability-aware
> backoff).
>
> **The bridge cannot check that it talks to Zendure's broker.** The connection
> is encrypted, but the certificate the broker shows does not prove whose it is,
> and no setting of the bridge changes that. Somebody who can redirect the
> connection could read the telemetry and the login and control the units. With
> `CLOUD_TLS_VERIFY: true` the bridge insists on a certificate it can check, and
> the connection fails for as long as the broker shows this one. If you need the
> certainty, use local mode.

When the broker refuses the login, after five failed connects in a row and once
a day (every five minutes while the account lists no unit) the bridge logs in
again and takes over what has changed: the credentials
and the list of units. In local mode a unit that answers with another serial
number than the one in `LOCAL_DEVICES` counts as not reachable, and nothing is
written to it; the log names both numbers.

## Diagnostic CLI

```bash
zendure2mqtt-util discover                                   # browse mDNS for devices
zendure2mqtt-util report   --host 192.168.1.50               # dump /properties/report
zendure2mqtt-util resolve  --host 192.168.1.50 --lang de     # catalog-resolved preview
zendure2mqtt-util set      --host 192.168.1.50 --sn SF... --prop acMode --value 2
zendure2mqtt-util cloud-login   --token <app-token>          # test the cloud login
zendure2mqtt-util catalog-check --catalog zendure.yaml       # validate the catalog
```

## Configuration

All scalar keys in [`config-template.yaml`](config-template.yaml) can be
overridden via `ZENDURE_*` environment variables (e.g. `ZENDURE_MQTT_PASSWORD`).
Booleans accept `true`/`false`. With the web UI enabled (`WEB_ENABLE`), the
dashboard is served on `WEB_BIND` (default `127.0.0.1:8080`). It can write to
the units, so set `WEB_USER` and `WEB_PASSWORD` (both or neither) when it is
reachable beyond localhost (the add-on serves it through Ingress, which
authenticates).

Without these credentials the page answers requests for its IP address,
`localhost` and the name in `WEB_BIND`, and any other name gets a `403`. Opened
by a name (`http://nas.local:8080`) or through a reverse proxy without
credentials it needs one of these lists (env: comma-separated):

| Key | Holds |
|---|---|
| `WEB_ALLOWED_HOSTS` | the names the page is opened by, without port |
| `WEB_TRUSTED_PROXIES` | addresses or CIDR prefixes of proxies that sign their users in and pass the browser's `Host` header on; they may name any host |
| `WEB_ALLOWED_PEERS` | addresses or CIDR prefixes that may connect at all, with and without credentials; empty means every address |

`WEB_ALLOWED_PEERS` includes loopback only when it is listed: add `127.0.0.0/8`
when something on the same host or in the same container asks the page. The
Home Assistant add-on sets the last two itself: its page serves Ingress only,
unless `web_user` and `web_password` are set.

The UI's API is go-bridgeui's: `GET /api/health`, `/api/status` (health +
snapshot), `/api/snapshot`, `/api/items` (writable items), `/api/config`,
`/api/ui`, the SSE stream `/api/events`, and `POST /api/write` with
`{"device","key","value"}` (`device` is the unit's serial).

| Key | Default | Meaning |
|---|---|---|
| `MQTT_PORT` | `1883`, `8883` with `MQTT_TLS` | Broker port. An explicit value always wins over the TLS-dependent default. |
| `MQTT_TLS` | `false` | Connect to the broker over TLS (`tls://`) instead of plain TCP. |
| `MQTT_TLS_CA` | *(empty)* | Path of a PEM bundle with the CA certificate(s) the broker's certificate must chain to, for a broker signed by a private CA. Replaces the system trust store for this connection. A file that cannot be used stops the daemon at startup with an error naming it. |
| `MQTT_TLS_INSECURE` | `false` | **Dangerous.** Skip verification of the broker's certificate; the connection is then open to a man-in-the-middle. Explicit opt-in only, the daemon warns at startup. Cannot be combined with `MQTT_TLS_CA`. |
| `MQTT_TOPIC` | `zendure` | The instance name, the first level of every topic. |
| `MQTT_MAINTENANCE` | `true` | Enable the [maintenance topics](#maintenance-topics). |
| `MQTT_STATS_INTERVAL` | `60` | Seconds between `<name>/maintenance/stats` publishes; `0` switches them off. |
| `HASS_BIRTH_TOPIC` | *(empty)* | Where Home Assistant announces itself (its MQTT birth message). Empty means Home Assistant's default, `homeassistant/status`, whatever `HASS_BASE_TOPIC` is. Set it only if you changed the birth topic in the MQTT integration's options. |
| `EVCC_ENABLE` | `false` | Publish the [evcc profile](docs/evcc.md) (`<name>/status/<sn>/evcc/…`) and accept evcc's battery mode. |
| `EVCC_BATTERYMODE_TIMEOUT` | `0` | Seconds a battery mode other than `normal` stands without evcc sending it again before the bridge returns to `normal`; `0` = off. |

`MQTT_TLS_CA` / `MQTT_TLS_INSECURE` have no effect (and a warning is logged)
while `MQTT_TLS` is false. The TLS keys apply to the output broker only; the
Zendure cloud link has its own TLS setup (`CLOUD_TLS_VERIFY`).

> **`MQTT_TOPIC` is the only thing that keeps two instances apart.** Two
> instances of this bridge on one broker (two sites, two cloud accounts) with
> the same name write the same topics and overwrite each other's `connected`
> and `info`; nothing detects it. Give each instance its own name. The name
> must not contain `+` or `#`; a name with `/` is kept but is outside the
> convention (a tool scanning `+/info` will not see the instance, and the
> daemon says so once at start).
>
> The name also namespaces the Home Assistant identities — see
> [Home Assistant identities](#home-assistant-identities) — so changing it
> later re-keys every entity, exactly as it always has.

## MQTT topics

Since 0.10.0 the topics follow the
[mqtt-smarthome 2.0](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md)
convention, `<name>/<function>/<item…>` (openccu-loom ADR 0083, shared by the
projects of this family). `<name>` is `MQTT_TOPIC`, `zendure` unless
configured.

| Old (≤ 0.9.x) | New (0.10.0) |
|---|---|
| `zendure2mqtt/<sn>/<group>/<key>/state` | `zendure/status/<sn>/<group>/<key>` |
| `zendure2mqtt/<sn>/battery/<packSn>/<key>/state` | `zendure/status/<sn>/battery/<packSn>/<key>` |
| `zendure2mqtt/<sn>/<group>/<key>/set` | `zendure/set/<sn>/<group>/<key>` |
| `zendure2mqtt/bridge/status` (`online`/`offline`) | `zendure/connected` (`0`/`1`/`2`) |
| — | `zendure/status/<sn>/online` (`true`/`false`) |
| — | `zendure/info` |
| — | `zendure/maintenance/set/loglevel`, `…/set/restart`, `…/stats` |

`<group>` is `now`, `config`, `static` or `misc` (properties the catalog does
not map yet, published without a Home Assistant entity). Per unit at most 256
such properties and 16 battery packs are published; the log names a limit that
was reached (`coordinator.report_limit`).

**Status** items are retained, QoS 0, and always a status object:

```json
{"val": 50.39, "ts": 1791273600123, "lc": 1791273480000}
```

`val` is a JSON number in display units (no unit strings), an enum's stable
**token** (`charge`, `discharge`, `persist`, `volatile` — never a localised
label, whatever `LANGUAGE` says; Home Assistant shows the label through its
discovery templates), or a JSON boolean (`charge_active`, `discharge_active`,
`online`). `ts` is when the value was read and `lc` when it last changed, both
in milliseconds. A value is published when it changes and again after every
broker reconnect, not on every poll.

**`<name>/connected`** is retained: `0` from the Last Will and on a graceful
stop, `1` while the bridge is on the broker but its upstream is unusable, `2`
while it is operational. In local mode the upstream is usable while at least
one device is reachable; in cloud mode while the cloud MQTT session is up.
**`<name>/status/<sn>/online`** says whether that one device is reachable:
locally, whether it answers its HTTP API — it goes `false` at the second
failed poll in a row, not the first, and `true` again at the next answer; in
cloud mode every device the cloud lists is `true` and is re-published as soon
as a dropped session is back (the drop itself shows on `<name>/connected`).

**`set`** takes a plain value or `{"val": …}` on the item's own path. Numbers
are clamped to the entity's range and converted to the device's raw units;
enums take the token in any case, a German or English label, or the raw code;
the switches take `true`/`false`, `1`/`0`, `on`/`off` or `yes`/`no`. Empty
and retained messages are ignored, the subscription is QoS 1 (publish at QoS 0
if a duplicate would matter to you), and a rejected or failed request is
logged at `warn` with its topic and payload. A request is not echoed; the
status follows from the device's re-read.

```bash
mosquitto_pub -t zendure/set/SF2400AC0012345/config/ac_mode -m discharge
mosquitto_pub -t zendure/set/SF2400AC0012345/config/input_limit -m '{"val": 1200}'
```

**`<name>/info`** is retained JSON published on every broker connect:
`name` (`go-zendure2mqtt`), `version`, `spec` (`2.0`), `go`, `host`, `pid`,
`started`, `maintenance`, plus `commit`, `build_date` and `connection`.

### Units that are gone

A unit you remove from `LOCAL_DEVICES` or from the Zendure account gets
`<name>/status/<sn>/online` false. Its values, entities and their history stay
until you delete the device. That removes its entities and its discovery
document; its status topics stay on the broker until you clear them. A battery
pack that is missing for a day while the unit reports others loses its values;
its device stays too. While the bridge runs, a device you delete can come back
when Home Assistant or the broker restarts: restart the bridge first.

At a start the bridge clears the `evcc` topics while `EVCC_ENABLE` is off. Two
things it leaves, for you to clear on the broker (an empty retained message):
the topics under a former `MQTT_TOPIC`, and the discovery documents
`homeassistant/device/<node-id>/config` after `HASS_ENABLE` was switched off.

### Upgrading from 0.9.x

This is a clean break: no compatibility switch publishes the old topics.
Home Assistant users have nothing to do — the discovery documents re-point
every entity to the new topics, and every entity keeps its id, name, area,
history and automations. Anything that reads the raw topics (Node-RED flows,
dashboards, scripts) must move to the new ones and parse `val` out of the
status object; plain `1`/`0` and localised labels are gone from the wire.

On every start the daemon clears what the old layout left retained under the
**old root** — `MQTT_TOPIC` if you configured it, `zendure2mqtt` if you did
not: `<old>/bridge/status` and, for every device serial it knows, exactly the
old `<old>/<sn>/<group>/<key>/state` (and `…/set`) shapes. It never clears by
prefix, never touches another instance's devices, and never touches a topic
whose second level is a function name (`status`, `set`, …).

### Maintenance topics

On by default (`MQTT_MAINTENANCE: false` disables them):

| Topic | Effect |
|---|---|
| `<name>/maintenance/set/loglevel` | `error`, `warn`, `info` or `debug`; changes the daemon's log level until the next start |
| `<name>/maintenance/set/restart` | graceful shutdown (`connected` → `0`), exit 0 — only when a supervisor restarts the process and not within 30 s of the daemon's start; refused at `warn` otherwise |
| `<name>/maintenance/stats` | retained process statistics every `MQTT_STATS_INTERVAL` seconds |
| `<name>/maintenance/set/report` | a unit's serial number, as in its topics: cuts its device profile report (see [Diagnostic reports](#diagnostic-reports)) in the background; a request while one runs is dropped |
| `<name>/maintenance/report` | retained head of the newest diagnostic report (`id`, `kind`, `subject`, `model`, `trigger`, `start`, `end`, `outcome`, `code`, `responsibility`, `summary`), published when a report is kept — for a Home Assistant notification |

Whether a supervisor restarts the daemon is answered by
`ZENDURE_SUPERVISED` (`1`/`true` or `0`/`false`) when set, otherwise detected
(Kubernetes or a container). A systemd unit has to say so: the one of
`script/install.sh` does; give a unit of your own `Restart=always`
(`on-failure` does not start a process again after a clean exit) and
`Environment=ZENDURE_SUPERVISED=1`, or the restart is refused. A container
started without a restart policy is detected as supervised and would stop for
good on a restart — set `ZENDURE_SUPERVISED=0` there. The Home Assistant add-on
sets it to `0`.

> **Security.** Anyone who may publish on the broker can restart the daemon or
> raise its log level through these topics. Give the bridge its own broker
> user with ACLs limited to `<name>/#` and the discovery prefix, and keep
> other clients off `<name>/maintenance/#`; on a broker you cannot secure, set
> `MQTT_MAINTENANCE: false`.

## Home Assistant discovery, and downgrading

### Home Assistant identities

Every entity is available while `<name>/connected` is `2` **and** its unit's
`<name>/status/<sn>/online` is `true` (`availability_mode: all`); a battery
pack follows its unit.

The `unique_id`s, device identifiers and node ids are namespaced with the
**identity root**: the topic root every release before 0.10.0 used —
`MQTT_TOPIC` if you set it, `zendure2mqtt` if you did not. 0.10.0 changed the
*default name* to `zendure` and that moved the topics only, so an instance that
never set `MQTT_TOPIC` publishes under `zendure/…` and keeps its identities
`zendure2mqtt_<sn>_…`. Changing `MQTT_TOPIC` deliberately still re-keys every
entity, as it always has.

### Discovery documents

Discovery uses the device-based format: **one retained document per device**,
at `<HASS_BASE_TOPIC>/device/<node-id>/config`, where the node id is the
device identifier — `<identity-root>_<sn>`, and
`<identity-root>_<sn>_pack_<packSn>` for each battery pack, with the serial in
its original case. Releases up to
0.7.x published one retained config per entity at
`<HASS_BASE_TOPIC>/<platform>/<unique_id>/config`; the first start after
upgrading retracts those and *then* publishes the documents, in that order,
and your entities keep their ids, names, areas, history and automations
because `unique_id` is unchanged.

When Home Assistant announces itself (its birth message), the daemon
publishes the documents again. It listens for that on
`homeassistant/status` whatever `HASS_BASE_TOPIC` says: Home Assistant
announces itself there by default also under another discovery prefix.
Set `HASS_BIRTH_TOPIC` only if you changed the birth topic in the MQTT
integration's options.

> **Downgrading to 0.7.x or earlier needs one manual step.** The documents
> stay retained on the broker, and an older release republishing per-entity
> configs is refused by Home Assistant for exactly the same reason,
> symmetrically: one
> `WARNING [mqtt.entity] Received a conflicting MQTT discovery message` line
> in *its* log, nothing on the wire, and no entities. Clear every document
> first:
>
> ```bash
> mosquitto_pub -h <broker> -u <user> -P <password> -t <topic> -r -n
> ```
>
> **Take `<topic>` verbatim from the daemon's own `hass.bundle_published`
> log line**, one per device and per pack, rather than composing it — the
> prefix is `HASS_BASE_TOPIC` (default `homeassistant`, but an operator
> setting) and the node id carries the identity root and the serial as the
> device reports it. `-h`/`-u`/`-P` are required on an authenticated broker, which
> the Home Assistant Mosquitto add-on is; drop them only for an anonymous
> broker on localhost. Because nothing was re-keyed, the old release then
> re-adopts the same entities with their history intact.
>
> Downgrading from 0.10.x to 0.9.x needs no discovery step — both publish their
> documents at the same topics with the same ids, so the old release replaces
> them — but it publishes the old topics again, and the new layout's retained
> `zendure/…` topics stay until cleared
> (`mosquitto_sub -t 'zendure/#' -v --retained-only` lists them).

See [`changelog.md`](changelog.md) for the full migration note, and
[`addon/DOCS.md`](addon/DOCS.md) for the add-on's copy.

## Diagnostic reports

Every start, every unit that misses two polls in a row, every cloud login or
session that fails or drops, and every refused or failed `set` leaves a
**diagnostic report**: the steps with their typed errors (the cloud's login
code, the unit's HTTP status, the broker's reason code) and the debug log of
exactly that operation — whatever `DEBUG` is set to. A fixed table of codes
reads it into a diagnosis with who acts and what to try. The web UI lists the
reports under **Diagnostics**; "Open issue" opens the bug form prefilled and
copies the report for pasting. No variant carries the app token, its app key
or a password, nor the login of the cloud's broker; the public one also hashes
serial numbers, addresses, names, the output broker's host, the logins and this
computer's name and home directory.

For a unit with missing or wrong values, **Create device profile** lists
every property and battery-pack value of its last report with what the
bridge makes of it (curated by `zendure.yaml`, state topic only, or unknown
to the catalog), and a **learn recording** captures every value the unit
reports while you operate it, with your notes. Both go into the *Device
support* issue form.

The newest 20 reports per kind are kept in `$ZENDURE_DATA_DIR/diagreports`
(the add-on: `/data/diagreports`; the service of the Linux installer:
`/var/lib/go-zendure2mqtt/zendure2mqtt/diagreports`), else
`$XDG_STATE_HOME/zendure2mqtt/diagreports` or
`~/.local/state/zendure2mqtt/diagreports`; without a writable directory they
stay in memory. In the container image it is `/data`; mount a volume there.
With `EVCC_ENABLE` the same data directory keeps the evcc battery mode over a
restart ([docs/evcc.md](docs/evcc.md#battery-modes)).

| Code | Who acts | Meaning |
| --- | --- | --- |
| `local-unreachable` | network | the unit's local API did not answer two polls in a row (or a write) |
| `local-bad-response` | unit | the unit answered with an HTTP error or not with a report |
| `cloud-token-invalid` | you | `CLOUD_APP_TOKEN` does not decode to `<api_url>.<appKey>` |
| `cloud-login-refused` | you | the cloud refused the login (its code and message are in the report) |
| `cloud-unreachable` | network | the cloud API or broker did not answer |
| `cloud-mqtt-failed` | Zendure | the cloud broker refused or ended the session, or a write found it down |
| `catalog-invalid` | you | `zendure.yaml` could not be read |
| `device-unknown`, `property-not-writable`, `value-invalid` | you | a `set` names an unknown unit, a read-only property or a value outside its range |
| `write-refused` | unit | the unit answered a write with an HTTP error |
| `config-invalid`, `mqtt-*`, `internal` | — | shared by all bridges (go-bridgeui) |

## Development

```bash
go build ./...
go test ./...
make check            # vet + fmt-check + lint + tidy-check + test (needs dev tools, see `make setup`)
```

See [docs/konzept.md](docs/konzept.md) for the architecture and design notes,
and [docs/provenance.md](docs/provenance.md) for where the facts about the
device and the files of this repository come from.

Parts of go-zendure2mqtt are developed with agentic AI assistance, primarily
[Claude Code](https://www.anthropic.com/claude-code). Incoming issues are
likewise triaged and analysed with AI help. Every change is still reviewed by
a human maintainer and has to pass the project's test suite before it lands —
AI accelerates the work, it does not replace the review gate. If you want to
contribute — with or without AI assistance — please read the
[AI contribution policy](AI_POLICY.md) first.

## Acknowledgements

This project is primarily based on the official
[**Zendure zenSDK**](https://github.com/Zendure/zenSDK) — Zendure's own
documentation of the local device control protocol (`properties/report` /
`properties/write` and the device API used by the local backend).

The [`Zendure/zendure-ha`](https://github.com/Zendure/zendure-ha) Home Assistant
integration by **peteS-UK** (MIT licensed) is the source of the cloud side —
the signed `deviceList` login (the signing key, the `SHA1` signature scheme) and
the `zenHa` client id. Many thanks to
peteS-UK and the contributors of that project.

The Home Assistant add-on icon (`addon/icon.png`) is the Zendure brand logo,
taken from the [`home-assistant/brands`](https://github.com/home-assistant/brands)
repository (`custom_integrations/zendure_ha/icon.png`). It is a Zendure trademark
and remains the property of Zendure; it is used here only to identify the
supported hardware and is not covered by this project's MIT license.

## License

MIT — see [LICENSE](LICENSE). What comes from another work is listed with its
licence in [THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md).
