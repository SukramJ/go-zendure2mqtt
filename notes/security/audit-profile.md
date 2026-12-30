# Security audit profile

What a security audit of this bridge starts from. It is the input of the
owner's `security-audit` method, which several repositories share and which is
kept outside this one. The page describes structure, assumptions and decisions.
It never names an open finding. Report a vulnerability privately to the owner,
not in an issue.

go-zendure2mqtt bridges Zendure batteries to MQTT, over their local HTTP
interface or over Zendure's cloud broker.

## What is worth protecting

1. **Control of the battery**: charge and discharge power, mode, limits.
2. **The cloud's app token** and the broker login derived from it.
3. **Credentials** of the home's MQTT broker and the web page.
4. **Personal data**: serial numbers, consumption over the day.
5. **Availability.**

## Attackers

| Attacker | Has | In scope |
| --- | --- | --- |
| Device on the LAN | reaches the web page where it is bound to the network; may answer as a battery, also over mDNS | yes, the reference attacker |
| Position between the bridge and Zendure's cloud | the traffic of cloud mode | yes |
| Client on the MQTT broker | may publish below the topic root | yes, for what goes beyond the documented commands |
| Web page in the operator's browser | cross-site requests, DNS rebinding, framing | yes |
| Reader of a published report | the public form | yes |
| Other add-on or container on the host | the hassio network | yes |
| Local user on the host | configuration and data directory | yes for permissions |
| Operator | configuration | no |

## Entry points

| Entry point | Default | Protection | Code |
| --- | --- | --- | --- |
| `<name>/set/...` | on | the broker's access control; writable catalogue items only | `internal/coordinator/`, `internal/catalog/` |
| evcc commands | off (`EVCC_ENABLE`) | the same | `internal/evcc/`, `internal/coordinator/evcc.go` |
| Maintenance topics | on (`MQTT_MAINTENANCE`) | the broker's access control | go-hamqtt `publisher` |
| Answers of the local HTTP interface | on (`CONNECTION: local`) | none by protocol; JSON decoding | `internal/zendure/local/` |
| mDNS answers | with the browser of the page or the command line | parsing | `internal/discovery/mdns.go` |
| Cloud login answer and cloud messages | off (`CONNECTION: cloud`) | JSON decoding | `internal/zendure/cloud/` |
| Stored battery mode `evcc-batterymode-<sn>.json` in `ZENDURE_DATA_DIR` | read at start | readable by the bridge's user only; values checked against the catalogue | `internal/evccstore/store.go`, `internal/coordinator/evcc.go` |
| Web page and its API, reports included | standalone off and bound to loopback; add-on on, Ingress only until a password is set | go-bridgeui: Basic auth, Host, peer and same-origin checks | `internal/web/web.go` |
| Configuration file, environment, add-on options | on | validation | `internal/config/`, `script/run.sh` |
| Installer, run as root through a pipe | on demand | checksum of the release | `script/install.sh` |

## Outbound connections

| To | Trust | Code |
| --- | --- | --- |
| Battery, plain HTTP | none by protocol | `internal/zendure/local/client.go` |
| Zendure's cloud API, HTTPS | system roots; the address comes from the app token | `Login` in `internal/zendure/cloud/` |
| Zendure's cloud broker, TLS | not verified unless `CLOUD_TLS_VERIFY` is set | `internal/zendure/cloud/source.go` |
| MQTT broker | plain by default; TLS verified unless `MQTT_TLS_INSECURE` | `internal/config/` |

## Expected from libraries

| Module | Expectation |
| --- | --- |
| go-bridgeui | no route answers without the password when one is set; a foreign page cannot trigger a write; no registered secret in a report |
| go-hamqtt, go-mqtt | retained commands are not executed; packet sizes are limited |

## Checks that already run

| Check | Covers | Does not cover |
| --- | --- | --- |
| gosec through golangci-lint, CodeQL (Go), govulncheck, go-licenses | data flow in Go, advisories | shell scripts |
| `internal/process/fuzz_test.go` | processing of values | command payloads, mDNS, cloud messages |

## Accepted by decision

| Decision | Where it is recorded |
| --- | --- |
| The cloud broker's certificate is not verified by default | `config-template.yaml`, `internal/zendure/cloud/source.go` |
| Whoever may publish on the broker can use the commands and the maintenance topics | `config-template.yaml` |
| Without credentials the page is open to every permitted peer, writes included | go-bridgeui's audit profile |
| Failed logins are not throttled, plain HTTP | go-bridgeui's audit profile |

## Slices

Topic letters are those of the method's catalogue: A authentication, C
browsers, D network position, E parsers, F injection, G files, H outbound
requests, I secrets, J concurrency, K supply chain, L MQTT bridges.

| # | Slice | Files | Topics | Last audit |
| --- | --- | --- | --- | --- |
| 1 | Batteries, cloud, commands | `internal/zendure/`, `internal/discovery/`, `internal/coordinator/`, `internal/catalog/`, `internal/process/`, `internal/virtual/`, `internal/evcc/`, `internal/hass/`, `internal/harender/`, `internal/source/`, `internal/state/` | D, E, F, H, I, J, L | 2026-12-30, `0a4b9a5` |
| 2 | Web page, reports, configuration | `internal/web/`, `internal/diag/`, `internal/config/`, `cmd/` | A, C, F, G, I | 2026-12-30, `0a4b9a5` |
| 3 | Delivery | `.github/`, `script/`, `addon/`, `Dockerfile`, `Makefile` | K | 2026-12-30, `0a4b9a5` |
