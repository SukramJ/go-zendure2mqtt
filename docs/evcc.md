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
| `battery/batterymode` | — | `normal` · `holddischarge` · `charge` · `discharge`, the mode the unit has confirmed (below); `unknown` while the bridge cannot tell (below) |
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
| `holddischarge` | `outputLimit` 0 — no discharge; charging stays as the unit has it set. After `charge` or `discharge` also `acMode` and `inputLimit`, as they were before the bridge wrote them |
| `charge` | `acMode` 1 (input), `inputLimit` = the unit's `chargeMaxLimit` (or `CHARGE_ACTIVE_VALUE` when it reports none), `outputLimit` 0 |
| `discharge` | `acMode` 2 (output), `outputLimit` = the unit's `inverseMaxPower`, `inputLimit` 0 — refused with a warning while the unit reports no `inverseMaxPower` above 0 |
| `normal` | of `acMode`, `inputLimit`, `outputLimit` and `smartMode` those the bridge has written and not given back yet, exactly as they were before the first other mode |

The other modes also write `smartMode` 1, so evcc's frequent changes are not
written to the unit's flash; `normal` restores the previous `smartMode` with
the rest. evcc's `holdcharge` (4) is refused with a warning.

`holddischarge` means the unit's own settings with `outputLimit` 0 and
`smartMode` 1, whichever mode came before. Right after `charge` the bridge
therefore puts `acMode` and
`inputLimit` back, so by its settings the unit no longer charges from the grid
because of evcc, and charges from surplus as you had set it. Right after
`discharge` it is the same the other way round. The tests check what the bridge
writes; how a real unit behaves on the change from one mode to the other has not
been verified.

`discharge` is evcc's forced discharge (feed-in when the tariff pays for
it). Beyond the house's own consumption the unit only feeds into the grid
with **Energy Export** enabled in the Zendure app — the same requirement
evcc's own template states.

`holddischarge`, `charge` and `discharge` write only what differs: a mode evcc
re-sends unchanged costs no write once it is confirmed, and a unit that drifted
(a change in the Zendure app) is put back on the next re-send. The exception is a
change of mode: a setting the bridge has written and not given back is written
whatever the unit reports, because the report may be older, unless the mode
before is confirmed and had set it to the same value. That includes the `acMode`
and `inputLimit` which `holddischarge` puts back. `normal` writes
back the properties the bridge has written, whatever the unit reports; in cloud
mode without those the unit has already reported at their earlier value.

A mode is refused with a warning while the unit has not reported the settings
it would overwrite: `normal` could not restore them. `holddischarge` is also
refused if the file below lacks the earlier value of an `acMode` or `inputLimit`
the bridge has written; the mode before then stays, and `normal` restores the
settings the file has.

**The way back to normal.** Before the bridge writes a mode, it stores the
unit's own settings, the wanted mode and the time of the command in the data
directory: `evcc-batterymode-<sn>.json` in `$ZENDURE_DATA_DIR` (the add-on:
`/data`), else in `$XDG_STATE_HOME/zendure2mqtt` or
`~/.local/state/zendure2mqtt`; the service of the Linux installer uses
`/var/lib/go-zendure2mqtt/zendure2mqtt`. So `normal` finds the way back after a
restart and after a write whose answer was lost. Such a write may have reached
the unit: `batterymode` is `unknown` until it is confirmed. A `normal` is
repeated until the unit confirms it, at most about a minute apart and as soon as
the unit or the cloud session is back, whatever `EVCC_BATTERYMODE_TIMEOUT` says.

What confirms a write:

- **Local mode:** the unit's answer to it (HTTP status 200). For a mode other
  than `normal` whose answer was lost, a later report that shows its settings
  does too. A report the bridge asked for before its last write to the unit was
  answered, or given up on, does not count for the settings in the table above:
  it may be from before that write. All its values are
  published as usual, only the battery mode does not use these settings from it.
- **Cloud mode:** only the unit's reports, because the cloud gives no answer to
  a write. A change that writes something therefore shows `unknown` first, and a mode
  evcc repeats meanwhile is written again. `normal` is done when each setting
  the mode had written was reported at its earlier value.

Two limits of cloud mode: the bridge cannot tell whether the unit sent a report
before or after a write arrived, so a late one with the same values can confirm
too early. And whether a unit reports a setting again that it already had is not
known here. If it does not, `batterymode` stays `unknown` and the write is
repeated until the unit reports the setting. If you need the certainty, use
local mode.

**After a long downtime** the bridge goes on from the file: if it says that a
mode was active, `normal` or the timeout writes the earlier settings back, also
over a correction you made by hand while the bridge was off. Check the unit's AC
mode and limits afterwards, or delete the file before the start if you have
already restored them.

The file is used only if `zendure.yaml` has the values of the settings in it
(the codes of a `value_map`, at least `min`; above `max` is allowed, because the
unit had it); otherwise the log says `coordinator.evcc_state_unreadable`, the file
is kept as `.unreadable`, and the bridge starts as without one (below).

**Settings the bridge did not write stay.** If you change the charge limit
during `holddischarge`, which does not touch it, `normal` leaves your value. The
same holds for the AC mode and charge limit `holddischarge` put back after
`charge` or `discharge`, once the hold is confirmed and a report has shown that
setting at its earlier value. A setting the mode did write goes
back to its earlier value, also when you changed it meanwhile.

**Without a data directory**, or when the file cannot be written (the log says
`coordinator.evcc_state_in_memory` or `coordinator.evcc_state_not_saved`), all
of this lives in memory, and the bridge writes the unit's own settings back when
it stops; in cloud mode it cannot wait for the report that shows them. After a crash or a power cut it does not know them. A container needs
a volume on `/data`, or the file is lost with the container.

On a full disk the bridge removes an older file that says `normal` before it
writes a mode, so that the next start does not take the mode's settings for the
unit's own. If it can neither save the mode nor remove that file, it refuses the
mode. `normal` is never refused for this.

If there is no file and the unit already runs on settings one of the modes
writes, the bridge cannot tell whose they are: `batterymode` is `unknown`, and
every battery mode is refused with a warning, because the bridge would take
these settings for the ones to restore. The same holds for the first start of
this version during a mode. **What to do:** set the unit's AC mode and limits
once by hand (Home Assistant or the Zendure app); the next report ends the
state.

If you switch `EVCC_ENABLE` off while a mode is active, the next start returns
the unit to its own settings. Before you remove the bridge, send `normal`.

`EVCC_BATTERYMODE_TIMEOUT` (seconds, default 0 = off; add-on option
`evcc_batterymode_timeout`) returns the unit to `normal` when another mode
stands that long without evcc sending a battery mode again, so an
evcc that stopped never leaves the battery locked. The time goes on
while the bridge is restarted (with a data directory, see above), and it also
covers a mode whose write had no answer. evcc sends a mode only when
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
