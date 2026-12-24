# evcc

go-zendure2mqtt exposes the **shared evcc profile** — one MQTT surface that
go-zendure2mqtt, [go-keba2mqtt](https://github.com/SukramJ/go-keba2mqtt) and
[go-mtec2mqtt](https://github.com/SukramJ/go-mtec2mqtt) implement identically,
so an `evcc.yaml` reads the same for every device. evcc reads a Zendure unit as
a `custom` battery meter (and PV meter) over MQTT and controls the battery
through evcc's battery modes; the bridge stays the unit's only client.

Enable it with `EVCC_ENABLE: true` (env `ZENDURE_EVCC_ENABLE`, add-on option
`evcc_enable`). Works the same for the `local` and the `cloud` transport.
The snippet below is checked against evcc 0.321.

## Topics

```
<name>/status/<sn>/evcc/<role>/<key>    {"val": …, "ts": …, "lc": …}   retained
<name>/set/<sn>/evcc/<role>/<key>       plain value (or {"val": …})
```

`<name>` is `MQTT_TOPIC` (`zendure`), `<sn>` the unit's serial number (the
`SN` of `LOCAL_DEVICES`, also on the Home Assistant device page). Every unit
has its own tree, so several SolarFlows are several evcc batteries. evcc reads
every status value with `jq: .val`.

| Status item | Unit | Meaning |
| --- | --- | --- |
| `battery/power` | W | `packInputPower − outputPackPower`: positive while discharging, negative while charging |
| `battery/soc` | % | `electricLevel` |
| `battery/minsoc` | % | `minSoc` (discharge limit) |
| `battery/maxsoc` | % | `socSet` (charge limit) |
| `battery/maxchargepower` | W | `chargeMaxLimit` |
| `battery/maxdischargepower` | W | `inverseMaxPower` |
| `battery/batterymode` | — | `normal` · `holddischarge` · `charge` · `discharge`, the mode the bridge last applied (`normal` at start) |
| `pv/power` | W | `solarInputPower`, only on units that report solar inputs |

The four limits are the ones evcc's own `zendure-solarflow-battery` template
reads; each is published once the unit reports its property. The bridge
knows no energy counter of a unit, so the profile's optional `energy` and
`returnenergy` are not published.

| Command item | Payload | Effect |
| --- | --- | --- |
| `battery/batterymode` | `1` / `2` / `3` / `5` (what evcc sends) or `normal` / `holddischarge` / `charge` / `discharge` (`hold`, evcc's name before evcc-io/evcc#36103, still works) | see below |

### Battery modes

| Mode | Writes |
| --- | --- |
| `holddischarge` | `outputLimit` 0 — no discharge; charging stays as it was |
| `charge` | `acMode` 1 (input), `inputLimit` = the unit's `chargeMaxLimit` (or `CHARGE_ACTIVE_VALUE` when it reports none), `outputLimit` 0 |
| `discharge` | `acMode` 2 (output), `outputLimit` = the unit's `inverseMaxPower`, `inputLimit` 0 — refused with a warning while the unit reports no `inverseMaxPower` above 0 |
| `normal` | `acMode`, `inputLimit`, `outputLimit` and `smartMode` exactly as they were before the first other mode |

The other modes also write `smartMode` 1, so evcc's frequent changes are not
written to the unit's flash; `normal` restores the previous `smartMode` with
the rest. evcc's `holdcharge` (4) is refused with a warning.

`discharge` is evcc's forced discharge (feed-in when the tariff pays for
it). Beyond the house's own consumption the unit only feeds into the grid
with **Energy Export** enabled in the Zendure app — the same requirement
evcc's own template states.

Only what differs is written: a mode evcc re-sends unchanged costs no write,
and a unit that drifted (a change in the Zendure app) is put back on the next
re-send.

**Restart caveat:** the settings `normal` restores are kept in memory. If the
bridge restarts while another mode is active, it starts in `normal`
without them, and a later `normal` from evcc writes nothing — set the unit's
limits once by hand (Home Assistant or the Zendure app) in that case.

`EVCC_BATTERYMODE_TIMEOUT` (seconds, default 0 = off; add-on option
`evcc_batterymode_timeout`) returns the unit to `normal` when another mode
stands that long without evcc sending a battery mode again, so an
evcc that stopped never leaves the battery locked. evcc sends a mode only when
it changes; wrap the setter in evcc's `watchdog` (below) so it repeats, and set
the timeout to at least twice the watchdog's, e.g. `120`.

## evcc.yaml

evcc cannot ask an MQTT setter which battery modes it supports, so the meter
declares them in `batterymodes` — since evcc-io/evcc#32648 evcc refuses a
`batterymode` without that list (`battery mode: no supported modes, add
batteryModes`) and does not start. The names are evcc's (`hold` became
`holddischarge` in evcc-io/evcc#36103); leave out `discharge` if the battery
should never feed in.

Replace `HOA1NAH9KT2N0J` with your unit's serial and `zendure` with your
`MQTT_TOPIC` if you changed it. Leave out the `pv` meter on units without
solar inputs.

```yaml
meters:
  - name: zendure_battery
    type: custom
    power:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/power
      jq: .val
    soc:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/soc
      jq: .val
    minsoc:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/minsoc
      jq: .val
    maxsoc:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/maxsoc
      jq: .val
    maxchargepower:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/maxchargepower
      jq: .val
    maxdischargepower:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/battery/maxdischargepower
      jq: .val
    batterymode:
      source: watchdog
      timeout: 60s
      reset: ["1"]
      set:
        source: mqtt
        topic: zendure/set/HOA1NAH9KT2N0J/evcc/battery/batterymode
    batterymodes: ["normal", "holddischarge", "charge", "discharge"]
    capacity: 2.88 # kWh, the capacity of your packs
  - name: zendure_pv
    type: custom
    power:
      source: mqtt
      topic: zendure/status/HOA1NAH9KT2N0J/evcc/pv/power
      jq: .val

site:
  title: Home
  meters:
    battery:
      - zendure_battery
    pv:
      - zendure_pv
```

## Freshness and failure

- The bridge publishes a value only when it changes, so a getter without new
  messages is not stale — do **not** put a `timeout:` on the getters, or evcc
  reports the meter as outdated while the battery sits idle.
- Reachability is `zendure/connected`: `2` while the bridge reaches the units,
  `1` when it does not, `0` when the bridge is down; each unit's own
  `zendure/status/<sn>/online` is `true` while it answers.

## The shared profile

The same contract holds for all three bridges (SukramJ/go-mtec2mqtt#75,
SukramJ/go-zendure2mqtt#66, go-keba2mqtt as the charger reference): the `evcc`
item group, evcc's units and signs (power positive = import / production /
discharge / consumption), `EVCC_ENABLE` off by default, idempotent commands,
and a `docs/evcc.md` whose snippet is checked against the topics the bridge
really publishes (`internal/evcc/docs_test.go`). Devices with several roles
nest them one level below `evcc` (`evcc/battery/soc`, `evcc/pv/power`).
