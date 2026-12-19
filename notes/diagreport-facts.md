# Diagnostic reports — the signals (fact note)

Wave 4 of go-bridgeui `docs/concept-v1-diagnoseberichte.md`. What this
bridge can see when something fails, read from its own code (2026-12-19,
main `bce3f37`); every code in `internal/diag/catalog.go` rests on one row
here. Line numbers are those of the branch `feat/diagreport`.

## Operations and their signals

| Operation | Where | Signal | Code |
| --- | --- | --- | --- |
| config load | `cmd/zendure2mqtt/main.go` `loadConfig` | `*config.ValidationError{Issues}` (`internal/config/validate.go:17`) | `config-invalid` |
| catalog load | `catalog.LoadFile` (`internal/catalog/load.go`) | `catalog: open …` / parse error | `catalog-invalid` |
| output broker | `lifecycle.Start` | go-mqtt `*mqtt.ReasonError` (CONNACK), TLS, net | `mqtt-auth-refused`, `mqtt-tls`, `mqtt-unreachable` |
| local poll | `local.Backend.pollOnce` (`internal/zendure/local/source.go:168`) | `FetchReport`: net error (`local: GET …: %w`), `*local.StatusError` (status ≠ 200), `local.ErrBadResponse` (body > 4 MiB or not a report) | `local-unreachable`, `local-bad-response` |
| local reachability | `observe`, `unreachableAfter = 2` (`source.go:66`) | a unit is unreachable after two missed polls; one miss is not | report after 2 failures (`diag.Attempts.FailAfter`) |
| cloud token | `cloud.DecodeToken` (`internal/zendure/cloud/login.go`) | `cloud.ErrTokenInvalid` (not base64, or no `<api_url>.<appKey>`) | `cloud-token-invalid` |
| cloud login | `cloud.Login` | `*cloud.LoginError{Code, Msg}` when the envelope's code ≠ 200 (`login.go:185`); net error on the POST | `cloud-login-refused`, `cloud-unreachable` |
| cloud session | `connectLoop` (`cloud/source.go`) | `client.Connect` error (`cloud.connect_failed`, :280): ReasonError or net; `ConnectionLost` (`cloud.connection_lost`, :300) | `cloud-mqtt-failed`, `cloud-unreachable`; a drop report on the next connect |
| set | `applySet` (`internal/coordinator/coordinator.go:984`) | `*setError` with `state.ErrUnknownDevice` / `ErrNotWritable` / `ErrInvalidValue`, or the backend's write error | `device-unknown`, `property-not-writable`, `value-invalid` |
| set write | `Backend.Write` | local: `*local.StatusError` (POST status ≠ 200), net; cloud: `cloud.ErrNotConnected` (:384) or a publish error | `write-refused`, `local-unreachable`, `cloud-mqtt-failed`, `cloud-unreachable` |
| readback | `reReadSoon` (750 ms, `coordinator.go:932`) | local re-reads; cloud has no read (`ErrNotImplemented`) and waits for the next report | the command report's "Property after the command" section after 3 s |

The cloud's login code and message are the cloud's own; the bridge does not
interpret them beyond "refused".

## What a report never carries

- `CLOUD_APP_TOKEN`, its decoded app key, `MQTT_PASSWORD`, `WEB_PASSWORD`
  (`diag.Secrets`; added to the redactor once the config is read).
- The cloud broker credentials from the login: they are never logged
  (`cloud/source.go` passes them to go-mqtt only).
- Hashed in the public variant: serials (`sn`, pack serials), the cloud
  device key, unit names, addresses (`local: GET http://<host>/…` in error
  texts; `Identify("device", sn, name, deviceKey, address)`).

Before this branch the console log had no redaction (`main.go`: plain
`TextHandler`); no log line carried a secret, so masking is defence in
depth.

## Log subjects

The capture finds a report's log by the subject attribute: local lines
carry `sn` (`local.poll_failed`, `coordinator.*`); the cloud backend's
logger now carries `subject=cloud`, the go-mqtt client's lines included.

## Storage and install

`ZENDURE_DATA_DIR` (the add-on's `script/run.sh` sets `/data`) →
`<dir>/diagreports`, else `$XDG_STATE_HOME/zendure2mqtt` or
`~/.local/state/zendure2mqtt`; before this branch the daemon kept nothing
on disk except the add-on's generated `/data/config.yaml`.
