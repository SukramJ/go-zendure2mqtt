# Konzept: go-zendure2mqtt

Bridge zwischen Zendure-Geräten (z. B. SolarFlow 2400 AC) und einem lokalen
MQTT-Broker, mit optionaler Home-Assistant-Auto-Discovery. Zwillingsprojekt zu
[`go-daikin2mqtt`](https://github.com/SukramJ/go-daikin2mqtt) (Cloud-Blueprint)
und [`go-mtec2mqtt`](https://github.com/SukramJ/go-mtec2mqtt) (Local-Blueprint);
es übernimmt deren Projekt-Setup.

**Stand:** gegen ein echtes SolarFlow 2400 AC geprüft — lokaler +
Cloud-Transport, HA-Discovery (Sub-Devices + i18n), virtuelle Switches,
Re-Read nach Write, Diagnose-Web-UI und HA-Add-on. Der mDNS-Browser ist
gebaut; das geprüfte Gerät meldet sich darüber nicht.

## 1. Kernidee

Lokal und Cloud nutzen **dasselbe Property-Datenmodell** (`electricLevel`,
`solarInputPower`, `acMode`, `inputLimit`/`outputLimit`, `socSet`/`minSoc`,
`packData[]` …) und nahezu identische Payloads (`{"properties": {…},
"packData": […]}`). Sie unterscheiden sich nur im **Transport**:

| | Lokal | Cloud |
|---|---|---|
| Transport | HTTP request/response | MQTT pub/sub (TLS) |
| Telemetrie | `GET /properties/report` (Poll) | subscribe `iot/{prodKey}/{deviceId}/properties/report` |
| Steuern | `POST /properties/write {sn, properties}` | publish `iot/{prodKey}/{deviceId}/properties/write` |
| Discovery | mDNS `_zendure._tcp` / feste IP | REST `POST {api_url}/api/ha/deviceList` |
| Auth | keine (LAN) | App-Token → Signatur-Login → MQTT-Creds |

Daraus folgt ein gemeinsames Geräte-/Property-Modell plus ein
`Source`/`Controller`-Interface (`internal/source`) mit zwei Implementierungen
(`local`, `cloud`). Coordinator, Katalog, HA-Discovery, Process und der
**Ausgabe-MQTT** (lokaler Mosquitto) sind transportneutral.

**Zwei MQTT-Rollen** im Cloud-Modus:
- **Ausgabe-Broker** (lokaler Mosquitto): publish normalisierter State +
  HA-Discovery, subscribe `set`-Befehle (`<name>/set/…`). Nutzt MQTT 5.0 (go-mqtt
  v1.0.0 Default).
- **Zendure-Cloud-Broker** (dynamisch aus dem Login, z. B.
  `mqtteu.zen-iot.com:8883`, TLS): subscribe Telemetrie, publish Steuerung.
  Reine Eingangsquelle. Fest auf `ProtocolV311` gepinnt — der
  Drittanbieter-Broker hat unbestätigten MQTT-5.0-Support.

## 2. Architektur / Pakete

```
cmd/zendure2mqtt        Daemon (Wiring: config→backend→coordinator→mqtt)
cmd/zendure2mqtt-util   Diagnose-CLI (discover, report, resolve, set, cloud-login, catalog-check)
internal/
  config                YAML + ENV (ZENDURE_*) + XDG + Validate
  zendure/model         Report/WriteRequest (gemeinsames Datenmodell)
  zendure/local         HTTP-Client + Poll-Backend (GET report / POST write)
  zendure/cloud         Token-Decode + Signatur-Login; Cloud-MQTT-Stream
  source                Source/Controller/Backend-Interfaces
  catalog               zendure.yaml: property → topic/group/platform/unit/scale/…
  process               Resolve: Skalierung, value_map, packData → Points; Topic-Helfer
  coordinator           Report→publish ; set→Write + sofortiges Re-Read ; HA-Discovery
  hass                  HA Auto-Discovery: Publizieren, Zurückziehen, Eigentum an Configs
  harender              Geräte-Dokumente und Topic-Layout (auf go-hamqtt)
  virtual               virtuelle Lade-/Entlade-Switches
  evcc                  evcc-Profil (Messwerte, Batteriemodus)
  evccstore             Batteriemodus über einen Neustart (eine Datei je Gerät)
  diag                  Diagnoseberichte: Codes, Klassifikation, Ablage
  discovery             dependency-freier mDNS-Browser (_zendure._tcp)
  state                 thread-safer Snapshot-Cache (nur bei aktivem Web-UI)
  web                   Adapter zur Web-UI von go-bridgeui (SSE, Steuerung)
  version               Build-Metadaten (LDFLAGS)
```

Der MQTT-Client ist das Modul `sukramj.dev/go-mqtt` (Codec + Lifecycle, TLS-fähig).

## 3. MQTT-Topic-Schema (Ausgabe)

Seit 0.10.0 nach der Konvention mqtt-smarthome 2.0 (openccu-loom ADR 0083),
`<name>/<funktion>/<item…>`; `<name>` = `MQTT_TOPIC`, Default `zendure`:

```
zendure/status/<sn>/now/<key>                Leistung, SoC, Status
zendure/status/<sn>/config/<key>             schreibbare Settings (Spiegel)
zendure/status/<sn>/static/<key>             rssi, Identität
zendure/status/<sn>/battery/<packSn>/<key>
zendure/status/<sn>/misc/<property>          nicht katalogisiert (ohne HA-Entity)
zendure/status/<sn>/online                   true|false, Gerät erreichbar
zendure/set/<sn>/<group>/<key>               ← Befehlstopic (gleicher Item-Pfad, QoS 1)
zendure/connected                            0|1|2 (LWT 0, retained)
zendure/info                                 Instanz-Info (retained)
zendure/maintenance/set/{loglevel,restart}   Wartung (abschaltbar)
zendure/maintenance/stats                    Prozessstatistik (retained)
homeassistant/device/zendure2mqtt_<sn>/config            retained Discovery (ein Dokument je Gerät)
homeassistant/device/zendure2mqtt_<sn>_pack_<packSn>/config   dito je Batteriepack
```

Bis 0.9.x: `zendure2mqtt/<sn>/<group>/<key>/state` bzw. `…/set` und
`zendure2mqtt/bridge/status` (`online`/`offline`). Jeder Status ist ein
Objekt `{"val","ts","lc"}` (ms); Zahlen als JSON-Zahl in Anzeigeeinheit,
Enums als Token (englischer `value_map`-Eintrag), Switches als JSON-Boolean.
`connected` = 2 solange der Upstream nutzbar ist (lokal: mind. ein Gerät
antwortet; Cloud: Cloud-Session steht), sonst 1. Die HA-Identitäten (unique_id,
Identifier, node id) hängen an der **Identity-Root** — `MQTT_TOPIC` falls
gesetzt, sonst `zendure2mqtt` —, nicht am neuen Default-Namen. Beim Start
räumt ein Sweep die retained Topics des alten Layouts unter der alten Root
(nur exakte alte Formen bekannter Seriennummern, nie per Präfix).

## 4. Property-/Steuerungs-Modell (SolarFlow 2400 AC)

- **Sensoren (RO):** `electricLevel` (% SoC), `solarInputPower`,
  `packInputPower`, `outputPackPower`, `gridInputPower`, `outputHomePower`,
  `gridOffPower`, `remainOutTime`, `hyperTmp` (→ °C: `(raw-2731)/10`),
  `BatVolt` (V, ÷100), `chargeMaxLimit` (W), `packNum`, `rssi`.
- **Steuerbar (RW):** `acMode` (1=Laden/2=Entladen), `inputLimit`/`outputLimit`
  (W), `socSet` / `minSoc` (Gerät liefert **Deci-Prozent** → `scale: 10`; beim
  Schreiben wird zurückskaliert: `raw = wert*scale + offset`), `inverseMaxPower`,
  `smartMode`.
- **Batterie-Packs:** `packData[]` → je Pack-SN eigene Sub-Entitäten
  (`socLevel`, `power`, `maxTemp`, `totalVol`, `maxVol`, `minVol`, `batcur`/A ÷10).
- Nicht katalogisierte Properties werden roh unter `…/status/<sn>/misc/<name>`
  publiziert (kein HA-Entity) — so geht nichts verloren.

Alles deklarativ in [`zendure.yaml`](../zendure.yaml).

## 4.1 HA-Discovery-Konventionen (wie go-daikin2mqtt)

- **`default_entity_id`** (ersetzt das von HA entfernte `object_id`): englisch,
  sprachneutral = `<platform>.<slug(Gerätename)>_<englischer Topic>`. Damit
  bleiben `entity_id`s stabil, während der Anzeige-`name` lokalisiert wird
  (deutsch bei `LANGUAGE: de`).
- **Availability** (seit 0.10.0): Liste aus `<name>/connected` (verfügbar ab 2)
  und `<name>/status/<sn>/online` (`true`), `availability_mode: all`; ein
  Batteriepack folgt seiner Einheit. Bis 0.9.x: `<root>/bridge/status`.
- **Batterie-Packs als Sub-Devices:** jedes Pack ist ein eigenes HA-Gerät
  (`identifiers: <identity-root>_<sn>_pack_<packSn>`), per `via_device` unter dem
  Hauptgerät verschachtelt; Haupt-Properties bleiben am Hauptgerät.
- **Reiche Geräte-Registry:** Hauptgerät mit `serial_number`, `model_id`
  (= `product`, z. B. `solarFlow2400AC`) und `configuration_url` (lokale
  Geräte-IP); Pack mit `serial_number` und `sw_version` (Pack-`softVersion`).
- **Virtuelle Switches** (`internal/virtual`): `charge_active` / `discharge_active`
  sind synthetische HA-Switches ohne Backing-Property. ON schreibt ein
  Property-Set (`acMode` + `inputLimit`/`outputLimit` + `smartMode`), der State
  wird aus dem Report abgeleitet (`acMode==1 && inputLimit>0` bzw.
  `acMode==2 && outputLimit>0`). Limits via `CHARGE_ACTIVE_VALUE` /
  `DISCHARGE_ACTIVE_VALUE`. Sie laufen als synthetische Points durch denselben
  Publish-/Discovery-Pfad; nur der `/set`-Schreibweg ist im Coordinator
  sondergehandhabt.
- **Select-i18n:** `value_map` (en) liefert die Tokens, die auf dem Draht
  stehen; `value_map_de` (de) nur die Anzeige-Labels in der Discovery
  (`options` + `value_template`/`command_template` mappen Token ↔ Label). Der
  `set`-Rückweg nimmt den Token (Groß-/Kleinschreibung egal), beide Labels oder
  den Rohcode. Nur Labels werden lokalisiert, nie Topics/IDs/Codes/Werte.
- **HA-Caveat:** Home Assistant benennt die `entity_id` einer bereits
  registrierten Entität nicht um; ein geänderter `default_entity_id` wirkt nur
  für neue Entitäten. Ein geänderter Device-Block hängt die Entität dagegen an
  das andere Gerät um (`mqtt/entity.py`, `device_info_discovery_update`).
- **Discovery-Format:** Geräte-basiert, ein retained Dokument je HA-Gerät unter
  `homeassistant/device/<node_id>/config` (node id = Device-Identifier). Es hat
  die 29 Einzel-Configs unter `homeassistant/<platform>/<unique_id>/config`
  ersetzt (0.8.0, openccu-loom ADR 0070); `unique_id` und `default_entity_id`
  sind unverändert, deshalb bleiben Historie, Namen und Automationen erhalten.
  **Reihenfolge ist zwingend:** erst die alten Configs zurückziehen, dann das
  Dokument publizieren — Home Assistant verweigert sonst das Dokument und
  schreibt dazu nur eine `WARNING [mqtt.entity]`-Zeile.

## 5. Cloud-Login (App-Token-Weg)

1. **Token** aus der Zendure-App ist Base64; dekodiert ergibt
   `"<api_url>.<appKey>"` (Split am letzten `.`).
2. **Signatur-Login:** `POST {api_url}/api/ha/deviceList`, Body `{"appKey": …}`,
   Header `timestamp`, `nonce`, `clientid: zenHa`, `sign`, mit
   `sign = SHA1(HAKEY + concat(sortByKey({appKey,timestamp,nonce})) + HAKEY)`
   (Hex, Upper-Case; `HAKEY = "C*dafwArEOXK"`).
3. **Response:** `mqtt{clientId,url,username,password}` +
   `deviceList[]{deviceKey, snNumber, productKey, productModel}`.
4. **Cloud-MQTT (implementiert):** MQTT/TLS-Verbindung zu `url` (z. B.
   `mqtteu.zen-iot.com:8883`), subscribe `iot/{productKey}/{deviceId}/#`
   und `/{productKey}/{deviceId}/#`, eingehend `…/properties/report` → gleiches Datenmodell wie lokal. Steuerung
   via publish `iot/{productKey}/{deviceId}/properties/write` mit
   `{deviceId, messageId, timestamp, properties}`.

Login **und** Cloud-MQTT-Stream sind in `internal/zendure/cloud` real
implementiert (auf dem Client von go-mqtt, mit eigener Reconnect-Schleife; Login
testbar via `zendure2mqtt-util cloud-login`).

**TLS-Hinweis:** Die Verbindung zum Zendure-Cloud-Broker ist verschlüsselt,
aber das Zertifikat des Brokers **belegt nicht, wem es gehört** (geprüft am
2026-12-30 von Linux aus). Die Bridge kann also nicht feststellen, ob sie mit
Zendure spricht. Eine strenge Prüfung (`CLOUD_TLS_VERIFY: true`) scheitert auf
jedem System, solange der Broker dieses Zertifikat zeigt; der Default bleibt
`false`. Eine weitere Option dafür gibt es bewusst nicht: ändern kann das nur
Zendure. Wer die Gewissheit braucht, nimmt den lokalen Transport.

**Reconnect-Härtung:** Das Cloud-Backend fährt eine eigene, **ereignisgetriebene
stabilitätsbewusste** Reconnect-Schleife (statt der generischen Lifecycle):
der Channel `TCPClient.ConnectionLost()` signalisiert Drops sofort; ein
gelegentlicher Drop wird in ~1 s aufgefangen, dauerhaftes Flapping per
Exponential-Backoff gedrosselt (1→2→…→30 s), Reset nach einer stabilen Session
(≥60 s). **Beobachtet:** der Zendure-Broker trennt diesen clientId **etwa jede
Sekunde** (Ursache nicht geprüft) → im Cloud-Modus kommt Telemetrie nur
tröpfchenweise; **für dieses Gerät ist der lokale Modus der empfohlene Weg.**

## 6. Sofortiges Re-Read nach Write

Ein erfolgreicher `/set` (Katalog-Property oder virtueller Switch) löst nach
`reReadDelay` (≈750 ms, damit das Gerät den Write übernimmt) ein One-Shot-`Read`
+ Republish aus — HA spiegelt die Änderung nach rund einer Sekunde statt erst beim nächsten
Poll. Dafür hat `source.Source` eine `Read(ctx, dev)`-Methode: lokal ein
HTTP-`GET /properties/report`, Cloud (push-basiert) liefert `ErrNotImplemented`
und fällt auf Stream/Poll zurück. Best-effort: ein transienter Lesefehler wird
geloggt und vom periodischen Poll aufgefangen.

## 7. Offene Annahmen

- Der lokale Report kommt komplett pro GET → **eine** Poll-Kadenz (`REFRESH`);
  Gruppierung erfolgt rein über den Katalog.
- Cloud-Broker-Host kommt dynamisch aus der Login-Response (nicht hartkodiert).
- `HAKEY` / `clientid: zenHa` / `/api/ha/deviceList` stammen aus der
  Home-Assistant-Integration
  [`Zendure/zendure-ha`](https://github.com/Zendure/zendure-ha)
  ([THIRD-PARTY-NOTICES.md](../THIRD-PARTY-NOTICES.md)).
