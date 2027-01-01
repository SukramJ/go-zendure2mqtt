# Changelog

Changes to the **go-zendure2mqtt** Home Assistant add-on. The add-on version
tracks the project release; see the project
[changelog.md](https://github.com/SukramJ/go-zendure2mqtt/blob/main/changelog.md)
for the full daemon details.

## Unreleased

Switch on **Watchdog** on the add-on's page, so that Home Assistant starts the
add-on again after a crash.

The web page is there before the MQTT broker and says when the broker is
missing. Cloud mode logs in again by itself when the credentials or the units of
the account change. In local mode a unit that answers with another serial number
is refused; the log names both numbers.

A report with only some values no longer removes entities or switches the charge
and discharge switches off. A unit you removed becomes unavailable and keeps its
history until you delete it; a battery pack's device is no longer removed when a
start does not see the pack.

If you run two instances with names of their own (`mqtt_topic`), their MQTT
client ids are now `zendure2mqtt-<name>`; broker rules by client id have to
follow.
- Library updates: go-bridgeui v0.13.0, go-hamqtt v0.47.0,
  go-mqtt v1.10.1, go-ha-catalog v0.6.3.

## 1.3.0

Update while evcc holds no battery mode. Otherwise the add-on refuses battery
modes with a warning until you set the unit's AC mode and limits once by hand.

evcc battery modes: the wanted mode and the settings `normal` restores are kept
in `/data`, so they survive a restart. `normal` is repeated until it has
arrived, and leaves settings alone that the add-on did not write.
`holddischarge` right after `charge` ends the forced charging: the add-on puts
the unit's AC mode and charge limit back to what they were before it first wrote
them, after `discharge` too. In local mode a report that a newer write has
overtaken no longer decides which settings `normal` restores. `batterymode` can
be `unknown` while a mode is not confirmed, in cloud mode after every change
until the unit reports it; an automation that compares it has to expect that.
Not verified on a real unit.

A command writes only values the catalogue has. If a unit runs
with a limit above 2400 W, the add-on cannot use the stored settings after a
restart during a battery mode. The
local connection stays with the configured address, and a unit's reports add a
bounded number of topics. The documentation says what the encryption of the
cloud connection does not cover. No option changed.

## 1.2.0

New options `web_user` and `web_password`. Without them the web UI is served
through Ingress only, also when you assign a host port in the Network section;
to open it by that port, set both, and Ingress then asks for them too. With only
one of them set the add-on stops at start with a message. Diagnostic reports for
an issue also hash the broker's host and the logins. An open page connects again
by itself after a restart of the add-on.

## 1.1.0

A diagnostic report that could not be written to disk opens all the same,
and the Diagnostics page gives the right advice for a command the bridge
cannot route and for a finished recording. The image carries
`THIRD-PARTY-NOTICES.md` and `LICENSE`. No option changed.

## 1.0.0

First stable release. evcc 0.321 starts with the documented `evcc.yaml`
again (the battery meter now declares `batterymodes`). The evcc profile
gains the battery limits evcc reads (`minsoc`, `maxsoc`,
`maxchargepower`, `maxdischargepower`) and the `discharge` mode (feed-in
needs *Energy Export* in the Zendure app); `hold` is now called
`holddischarge` and still accepted. No option changed.

## 0.19.0

Diagnostic reports: every failed start, connection or `set` leaves a
report with a stable code, who acts and what to try, without passwords or
the app token. The web UI's new Diagnostics section lists them and opens
the issue form prefilled; a device profile and a learn recording help to
integrate units with missing values. `maintenance/set/report` cuts a
profile over MQTT, `maintenance/report` carries the newest report's head.
Reports are kept in `/data/diagreports`. No option changed.

## 0.18.0

Updated MQTT, Home Assistant and web-UI libraries (Home Assistant
2026.12.2). The add-on is no longer built for 32-bit ARM (armv7). No
option changed.

## 0.17.0

Updated MQTT and Home Assistant libraries. The add-on now hears Home
Assistant's restart announcement on `homeassistant/status` even when you
changed the discovery prefix, and republishes the devices after it. New
optional option **`hass_birth_topic`**: set it only if you changed Home
Assistant's birth topic in the MQTT integration's options. After a broker
reconnect the first updates are no longer held back, and a restart
command is refused within 30 seconds of the add-on's start. No existing
option changed.

## 0.16.0

The web UI now looks like Home Assistant: in the add-on panel it follows
your Home Assistant theme (colours, light/dark, custom themes); opened
directly it uses Home Assistant's default colours. The sidebar entry is
now called **Zendure**.

## 0.15.0

TLS to the MQTT broker: new options `mqtt_tls`, `mqtt_tls_ca` and
`mqtt_tls_insecure`. Put a private CA bundle under `/ssl` or `/share` and name
it in `mqtt_tls_ca` (e.g. `/ssl/ca.crt`); set `mqtt_port` to the broker's TLS
port (usually 8883). With `mqtt_server` empty, a Home Assistant MQTT service
that reports TLS is now connected over TLS. Nothing changes for existing
plaintext setups.

## 0.14.0

The web panel is now the shared go-bridgeui dashboard, the same as in the
M-TEC and KEBA add-ons. It looks and works as before.

## 0.13.0

New web panel, the same as in the M-TEC and KEBA add-ons: status and
reachability of every unit, recent problems, live values, battery packs, the
evcc profile, and the unit's settings — which can now be changed from the
panel (operating mode and flash-relevant settings ask first). Updates live.
Nothing changes for MQTT or Home Assistant entities.

## 0.12.1

The web panel now shows the **evcc** profile values (battery power, state of
charge, battery mode, PV power) per unit when `evcc_enable` is on.

## 0.12.0

New: the shared **evcc** profile, off by default (`evcc_enable`). evcc can
read each SolarFlow as a battery (and PV) meter and switch it between
`normal`, `hold` (no discharge) and `charge` (charge from AC); `normal`
restores your previous settings. `evcc_batterymode_timeout` returns the
battery to `normal` when evcc stops. Setup and the `evcc.yaml` snippet:
[docs/evcc.md](https://github.com/SukramJ/go-zendure2mqtt/blob/main/docs/evcc.md).
Existing entities, options and behaviour are unchanged.

## 0.11.0

Dependency update (go-hamqtt 0.37.0); no change to entities, options or
behaviour. Updating needs no other action.

## 0.10.1

Fixes for 0.10.0; updating needs no other action.

- **Cloud mode:** after the cloud connection dropped, devices stayed
  unavailable until they reported again. They are available again as soon
  as the connection is back.
- **Local mode:** a single missed poll no longer makes a device (or, with
  one device, every entity) unavailable; it takes two in a row.
- **AC mode / smart mode:** a value the add-on does not know now shows as
  *unknown* instead of the last option — or *persist* for the smart mode —
  and is logged once so it can be added.
- **Cleared values** show as *unknown* instead of keeping their old state
  with a template error in the Home Assistant log.
- **Broker restarts without persistence:** the discovery documents are sent
  again on every reconnect, so the entities survive Home Assistant's next
  restart.

## 0.10.0

- **Breaking (MQTT topics): the topics follow the mqtt-smarthome 2.0
  convention.** `zendure2mqtt/<sn>/<group>/<key>/state` becomes
  `<name>/status/<sn>/<group>/<key>`, `…/set` becomes `<name>/set/…` on the
  same path, and `zendure2mqtt/bridge/status` becomes `<name>/connected`
  (`0`/`1`/`2`). Every value is a JSON object `{"val", "ts", "lc"}`; the AC
  and smart modes carry their English token instead of the localised label,
  the switches `true`/`false` instead of `1`/`0`. See DOCS.md for the table.
- **Home Assistant: nothing to do.** Entities move to the new topics by
  themselves and keep their ids, names, areas and history. They now also go
  unavailable when their device stops answering, not only when the add-on
  stops.
- **Raw-topic users** (Node-RED, dashboards, scripts) must move to the new
  topics. The old retained topics are cleared on start.
- **Option changes:** `mqtt_topic` may now be empty and is empty for new
  installs (meaning `zendure`); an existing install keeps its saved
  `zendure2mqtt`, so its topics read `zendure2mqtt/status/…`. New options
  `mqtt_maintenance` (default on) and `mqtt_stats_interval` (default 60 s)
  for the new maintenance topics; the restart command is refused in the
  add-on.
- `set` commands are now subscribed at QoS 1 and retained ones are ignored.

## 0.9.0

- Built with Go 1.27.1. Nothing changes for you: no option, topic, entity or
  discovery payload moves, and no action is needed on upgrade.
- Dependency update: the MQTT client library (go-mqtt v1.6.0), the Home
  Assistant catalog (go-ha-catalog v0.3.0) and the discovery library
  (go-hamqtt v0.35.0) move to their Go 1.27 releases.

## 0.8.0

- **Breaking (discovery format): Home Assistant discovery is now one retained
  *device document* per device instead of 29 per-entity configs.** The
  add-on retracts the old configs on first start and then publishes one
  document per unit and per battery pack. Nothing for you to do, and nothing
  is lost: `unique_id` is unchanged, so every entity keeps its id, name,
  area, icon, history and automations. **Home Assistant 2024.11 or newer is
  required from this release on.**
- **Rolling back to 0.7.x needs one manual step.** The retained device
  documents stay on the broker and would make an older add-on's per-entity
  configs be refused by Home Assistant — one
  `WARNING [mqtt.entity] Received a conflicting MQTT discovery message` line
  in its log and no entities. Clear each document first with
  `mosquitto_pub -h <broker> -u <user> -P <password> -t <topic> -r -n`,
  taking `<topic>` **verbatim from the add-on log's new
  `hass.bundle_published` lines** rather than composing it: the prefix is
  your `HASS_BASE_TOPIC` (default `homeassistant`, but an option), not a
  fixed `homeassistant/`. See DOCS.md.
- **Fixed: after an MQTT reconnect most entities could silently fail to
  appear.** The retractions were remembered as done per process rather than
  per connection, so a reconnect re-sent only 7 of 29 of them and published
  the device documents anyway — leaving 22 of 29 entities missing until the
  add-on was restarted. Fixed; no option changes.
- New `hass.bundle_published` log line, one per retained device document, so
  the exact topic can be copied rather than composed.

## 0.7.0

- Dependency update: MQTT client library bumped to v1.3.0 (upstream audit
  release — 42 fixes across concurrency, decoder robustness, and spec
  conformance). The output broker's reconnect now waits briefly before
  retrying if the connection drops right after connecting, instead of
  hammering the broker immediately. No add-on option changes; no action
  required.

## 0.6.1

- Dependency update: MQTT client library bumped to v1.2.0 (upstream hardening
  release — more robust reconnect handling, stricter protocol parsing). No
  add-on option changes; no action required.

## 0.6.0

- Codebase hardening pass covering untrusted-input parsing, HTTP client/server
  robustness, and concurrency. Highlights: the mDNS discovery parser can no
  longer be hung by a crafted LAN packet; device/cloud HTTP responses are now
  size-capped so a misbehaving peer cannot exhaust memory; the diagnostic web
  UI gained read/write/idle connection timeouts; a fatal map-race in cloud mode
  is fixed; inbound `/set` writes no longer block the MQTT read loop; and `/set`
  numeric commands are clamped to their advertised min/max (`NaN`/`Inf` and
  out-of-range values are rejected instead of reaching the hardware).
- Transient cloud-login and startup-subscription failures now retry instead of
  leaving the add-on running but idle until a manual restart.
- Home Assistant discovery no longer permanently deletes live entities when a
  device sends a transiently incomplete report.
- **Breaking (config):** `charge_active_value` / `discharge_active_value` no
  longer accept `0` (a `0` W limit was a silent no-op that got rewritten to the
  1200 W default). The valid range is now `1..2400`; leave the option unset for
  the 1200 W default.

## 0.4.0

- MQTT publishes to the output broker are now circuit-protected: when the
  broker stops acknowledging (link up, acks missing), publishes fail fast and
  a periodic probe tests recovery instead of every publish stalling on the
  ack timeout. State transitions appear as `zendure2mqtt.mqtt_breaker_state`
  warnings in the add-on log. Command subscriptions are unaffected.

## 0.1.4

- MQTT half-open connections are now detected and recovered. A broker or network
  drop without a TCP FIN/RST (e.g. a Mosquitto or Home Assistant restart) used to
  leave the read loop blocked in `ReadFrame` forever with no reconnect, and
  publishes timed out with `context deadline exceeded` until a manual restart. A
  PINGRESP watchdog now declares the connection lost when a keep-alive ping goes
  unanswered, so the existing reconnect logic re-dials automatically.

## 0.1.3

- Home Assistant discovery orphan cleanup: entities a newer release no longer
  publishes are cleared from the broker instead of lingering as "unavailable".
  Other integrations' and other devices' configs are never touched.

## 0.1.2

- Internal code-quality cleanup only (linter findings). No functional changes to
  the add-on.

## 0.1.1

- Add an add-on icon (the Zendure brand logo, sourced from `home-assistant/brands`)
  shown in the add-on store and the sidebar.
- CI supply-chain hardening and dependency bumps. No functional changes to the
  add-on itself.

## 0.1.0

- Initial release. Run the go-zendure2mqtt bridge as a Home Assistant add-on:
  bridges Zendure devices (e.g. the SolarFlow 2400 AC) to MQTT with Home
  Assistant auto-discovery — locally over the device's on-board HTTP API (zenSDK)
  or via the Zendure cloud — with an optional read-only diagnostic Web UI.
