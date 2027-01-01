# Resilience profile

What a resilience audit of this bridge starts from. It is the input of the
owner's `resilience-audit` method, which several repositories share and which
is kept outside this one. The page describes structure, promises and
decisions. It never names an open finding.

go-zendure2mqtt is one process between Zendure units, in the local network or
through the Zendure cloud, and one MQTT broker. It runs as a Home Assistant
add-on, a systemd service or a container. The profiles of go-mqtt, go-hamqtt and
go-bridgeui (`notes/resilience/audit-profile.md` in each) cover what the
libraries keep and promise; this page does not repeat it. "Not stated" means
that neither the documentation nor the code answers the question. Read at
v1.3.0 plus the step to go-bridgeui v0.12.0.

## What a user would lose

1. **The unit's own settings.** While an evcc battery mode is active the unit
   runs on settings of the bridge; the file below is the way back.
2. **Entities and their history**, when `MQTT_TOPIC` changes.
3. **Live values and control.** The units go on as they were last set.
4. **The cloud token**, which the user can make again in the app.
5. **Diagnostic reports.**

## State

| State | Where it is kept | Written when | Can it be recreated | Version mark | Code |
| --- | --- | --- | --- | --- | --- |
| Configuration, units, cloud token | add-on: options of the Supervisor, passed as environment and as `/data/config.yaml`; service: `/etc/go-zendure2mqtt/config.yaml`; container: under `/config` | add-on: on each start; else by the user or the first run of the installer | by the user | none | `script/run.sh`, `script/install.sh`, `internal/config` |
| evcc battery mode and the unit's own settings | `evcc-batterymode-<sn>.json` (0600) in the data directory: `ZENDURE_DATA_DIR` (add-on: `/data`), else `$XDG_STATE_HOME/zendure2mqtt` (service: under `/var/lib/go-zendure2mqtt`), else memory | before the bridge writes a mode: temporary file, sync, rename, directory sync | no | `"version": 1` | `internal/evccstore/store.go` |
| Catalogue `zendure.yaml` | beside the program (service: `/opt/go-zendure2mqtt`) | with a release; the user may change it | from the release; own changes by the user | none | `internal/catalog`, `script/install.sh` |
| What each unit and pack has reported | memory | with each report | by the unit's next reports | none | `internal/coordinator/reports.go` |
| Diagnostic reports | `diagreports` in the data directory, else memory | when a report is kept | no | `diagreport/v1` | `diag.Dir` |
| Cloud login and list of units | memory | at the login on each start, once a day, after a refused connect and after five failed ones | by a new login | none | `internal/zendure/cloud` |
| Discovery documents, status items, `connected`, `info`, `maintenance/…` | broker, retained | on a change and after every connect | yes, from the unit | ids with the identity root | `internal/hass`, `internal/coordinator` |

## Supported upgrades

| From | To | Way back | Where it is promised |
| --- | --- | --- | --- |
| 1.0.0 and later | topics, evcc profile and options are stable | not stated | changelog, 1.0.0 |
| before 0.8.0: one discovery config per entity | one document per unit and per pack; the old configs are removed first, ids stay | clear each document by hand, topic from the log line `hass.bundle_published` | `README.md`, `addon/DOCS.md` |
| before 0.10.0 | topics of mqtt-smarthome 2.0. The default name is `zendure`, the ids keep `zendure2mqtt`. Each start clears the old topics of the known units | to 0.9.x: no step for discovery; the new topics stay until they are cleared by hand | `README.md` |
| before 0.17.0 | birth topic `homeassistant/status` whatever the prefix; `HASS_BIRTH_TOPIC` changes it | not stated | changelog |
| before 0.18.0 on 32-bit ARM | no image | not stated | changelog |
| before 1.0.0 | evcc's `hold` is `holddischarge` | not stated | changelog |
| service before 1.1.0 or 1.2.0 | run the installer again: path of the catalogue, place for data, restart command | not stated | changelog |
| before 1.1.0 | keys in any case take effect; a key in two spellings is refused | not stated | changelog |
| before 1.2.0 | the page by host name needs `WEB_ALLOWED_HOSTS` or a login | not stated | changelog |
| before 1.3.0, during an evcc mode | modes are refused until the user sets AC mode and limits once | not stated | `docs/evcc.md` |

The mode file exists since 1.3.0. A file of another version is refused with
`coordinator.evcc_state_unreadable`. The oldest version an upgrade starts from
is not stated. A change of `MQTT_TOPIC` gives every entity a new id.

## Decided by the owner

Decided on 2027-01-01. Where a table on this page says "not stated" on one of these
points, the documentation does not state it yet and this decision counts.

- **Upgrade:** from every release. Versions may be skipped. A step by hand is allowed
  where the documentation names it, for example a renamed option.
- **Way back:** only with a copy made before the update. An older release must not
  silently damage newer data. Ways back that are already documented stay valid.
- **Power cut, full disk, missing peer:** what was confirmed stays, files stay
  readable, and the service goes on without a person or a restart. If the broker
  or the device is missing at start, the bridge waits for it.

## Dependencies

| Needs | If it is gone at start | If it goes while running | Code |
| --- | --- | --- | --- |
| Valid configuration, catalogue, CA file | the process ends with exit 1; no unit or no token: it starts and waits idle | read at start only | `cmd/zendure2mqtt/main.go` |
| MQTT broker | tried again after 1 s at first, at most every 30 s later; the web page and the polls run meanwhile | go-mqtt reconnects; then `connected`, `info`, documents, reachability and status items go out again | `cmd/zendure2mqtt/main.go`, `PublishOnline` |
| Unit, local mode | not waited for; asked every `REFRESH` seconds (15) | `online` is false from the second failed poll in a row; `connected` is 1 when no unit answers. An answer with another serial number or without values is a failed poll | `internal/zendure/local` |
| Zendure cloud | the login is tried again with a growing wait, 5 min at most | the session is tried again after 1 s, growing to 30 s; `connected` is 1. A new login follows a refused connect, five failed ones and every day, at least 5 min apart; one that fails changes nothing | `loginWithRetry`, `connectLoop` |
| Home Assistant | nothing waits for it | its birth message sends the documents again | `watchBirth` |
| evcc | nothing waits for it | the mode stays, unless `EVCC_BATTERYMODE_TIMEOUT` is set (default 0, off) | `runEVCCFallback` |
| Data directory | the mode is kept in memory and given back at a stop | the same, and the write is tried again; a mode is refused when an old file that says `normal` can neither be replaced nor removed | `persistEVCC`, `stopEVCC` |
| Free web port | logged as an error, tried again with a growing pause up to 30 s; the bridge goes on | does not apply | `internal/web` |
| Supervisor, systemd or Docker | the add-on manifest names no watchdog; systemd: `Restart=always` after 5 s; the image has no health check | the same | `addon/config.yaml`, `script/install.sh`, `Dockerfile` |

On a stop the accepted commands are carried out (3 s) and a mode without a file
is given back (3 s); then `connected` 0 goes out and the broker connection ends
(3 s together). Each time is a limit; in cloud mode the end of the session adds up
to 3 s. systemd waits 20 s; the time the Supervisor
allows is not stated.

The add-on runs without a `USER` line; `/ssl` and `/share` are read only. The
container runs as `nonroot`, the service as its own user.

## Promises

| Event | What the documentation promises | Where |
| --- | --- | --- |
| Restart or crash during an evcc mode | with a data directory, `normal` finds the way back and the timeout goes on | `docs/evcc.md` |
| The answer to a write is lost | `batterymode` is `unknown` until confirmed; `normal` is repeated | `docs/evcc.md` |
| Crash or power cut without a data directory | the unit's own settings are not known any more | `docs/evcc.md` |
| Long time without the bridge | the next start goes on from the file, also over a change by hand | `docs/evcc.md` |
| Removal of the bridge | the user sends `normal` first | `docs/evcc.md` |
| Bridge stops or dies | `connected` becomes 0 | `README.md` |
| Reports over a restart | kept, 20 per kind, where a data directory exists | `README.md`, `addon/DOCS.md` |
| Backup and restore, full disk, months of running | not stated | |

## Growth

| What grows with time or use | Limit | Code |
| --- | --- | --- |
| Properties without a name | 256 per unit, 64 per pack | `internal/process/limit.go` |
| Packs | 16 per unit | `internal/process/limit.go` |
| Length of names and values | 128 and 4096 bytes | `internal/process/limit.go` |
| Mode files | one per unit | `internal/evccstore/store.go` |
| Retained topics of units that are gone | they stay, with `online` false, until the user clears them | `README.md` |
| `/opt/go-zendure2mqtt.bak.<time>` | the newest one | `script/install.sh` |
| `zendure.kept.<time>.yaml` | one per list the user changed | `script/install.sh` |
| Reports | 20 per kind | go-bridgeui |

## Checks that already run

The tests named here use simulated units and a broker in memory. None of them
runs for hours. How a real unit behaves between two modes is not verified
(`docs/evcc.md`).

| Check | Covers | Does not cover |
| --- | --- | --- |
| `test` job: `TestEVCCModeSurvivesARestart`, `TestEVCCStop` | the way back over a restart and a stop, with and without a file | a crash in the middle of a write |
| `test` job: `TestSaveAndLoad`, `TestLoadRefusesWhatItCannotActOn` | the mode file; broken, foreign and newer files are refused | a full disk, a power cut |
| `test` job: `TestHomeAssistantIdentitiesSurviveTheConventionMove`, `TestLegacyConfigsAreRetractedBeforeTheDocument` | ids over the change of 0.10.0, the order of the change of 0.8.0 | a stop between the two steps; the way back |
| `test` job: `TestMigrationSweepClearsOnlyThisInstancesOldTopics` | old topics go, those of others stay, twice | a unit that is no longer configured |
| `test` job: `TestDeviceDocumentsAreRepublishedAfterABrokerLostItsStore`, `TestReconnectPublishesTheCurrentOnlineNotTheCachedOne` | documents and `online` after a reconnect | a broker that is missing at start: `TestStartWaitsForTheBroker` |
| `test` job: `TestPollReportsReachability`, `TestCloudReportsReachability` | when a unit counts as reachable | |
| `test` job: `TestUnitNamesTheCatalogAndAPlaceForTheReports`, `TestUnitIsStartedAgain`, `TestAddonOptionsAgree` | lines of the unit, options of the add-on | a run of the installer over an older one |
| `test` job: `internal/coordinator/resilience_test.go` | small reports, units and packs that are gone, an unsaved mode, interrupted searches, commands at a stop | a real unit |
| `test` job: `internal/zendure/cloud/relogin_test.go`, `TestAnotherDeviceAtTheAddress` | new logins, refused subscriptions, another unit at the address | the real cloud |
| `test` job: `cmd/zendure2mqtt/run_test.go` | the whole daemon without a broker, with a taken web port | |
| `test` job: `script/installcheck` | an update that runs out of space, does not start or is ended, with stubs for systemd; the add-on's device list on a full disk | a real systemd, a real Supervisor |
| `lint`, `security`, `coverage`, `fuzz-smoke`, `build` jobs, weekly `macos` | static checks, known vulnerabilities, licences, secrets, 10 s of fuzzing for `internal/process`, the build | behaviour in an outage |

## Accepted by decision

| Limit | Where it is recorded |
| --- | --- |
| A change of `MQTT_TOPIC` gives new ids | `README.md` |
| In cloud mode a late report can confirm a mode too early | `docs/evcc.md` |
| In cloud mode `online` means that the cloud lists the unit | `README.md` |
| The discovery documents stay when `HASS_ENABLE` is switched off, and the topics when `MQTT_TOPIC` changes | `README.md` |
| Without a data directory a battery mode is carried out all the same | `docs/evcc.md` |
| On a full disk a container's page and commands go on, and only reports and the mode file are missing | this page |
| A setting the mode wrote goes back to its earlier value, also over a change by hand | `docs/evcc.md` |

## Slices

The topic letters are those of the method's catalogue: A upgrade, B backup and
restore, C interrupted and refused writes, D start and stop, E lost
dependencies, F long runs, G locks and callbacks, H load, I notice and repair,
J delivery, L MQTT bridges. The other go-\*2mqtt bridges use the same numbers.

| # | Slice (event, process) | Files | Catalogue topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Upgrade, downgrade or restore, with the files, options and retained topics of the older version | `internal/config/`, `internal/hass/`, `internal/catalog/`, `zendure.yaml`, `internal/coordinator/migrate.go`, `internal/evccstore/`, `script/`, `addon/`, `Dockerfile` | A, B, J, L | 2027-01-01, 37f7c7f |
| 2 | The broker or Home Assistant goes and comes back, at start or while running | `cmd/zendure2mqtt/main.go`, `internal/coordinator/` | E, I, L | 2027-01-01, 37f7c7f |
| 3 | A unit or the cloud goes and comes back, at start or while running, with commands and evcc modes in between | `internal/zendure/`, `internal/coordinator/`, `internal/evcc/` | E, H, I | 2027-01-01, 37f7c7f |
| 4 | The bridge starts, stops, crashes or cannot write | `cmd/zendure2mqtt/main.go`, `internal/coordinator/evcc.go`, `internal/evccstore/`, `internal/diag/`, `script/`, `addon/` | C, D, I, J | 2027-01-01, 37f7c7f |
| 5 | Months of running, with units and packs that come and go and callbacks that wait | `internal/coordinator/`, `internal/process/`, `internal/state/`, `internal/web/` | F, G, H | 2027-01-01, 37f7c7f |
