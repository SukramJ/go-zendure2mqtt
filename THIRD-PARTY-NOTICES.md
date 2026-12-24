# Third-party notices

go-zendure2mqtt is licensed under the MIT License (see [`LICENSE`](LICENSE)).
A file with a portion of another project names it in its copyright line;
[docs/provenance.md](docs/provenance.md) states the rules.

## Works with portions in this tree

### zendure-ha — MIT

zendure-ha, Copyright 2024 peteS-UK, MIT
([text](licenses/MIT-zendure-ha.txt)).

- Source: <https://github.com/Zendure/zendure-ha>,
  `custom_components/zendure_ha/api.py` and `const.py`, read at `0b7b848fbcc7`.
- Portions: the cloud login in `internal/zendure/cloud/login.go` — the signing
  key, the client id and the order of the steps from the app token to the
  signed request.

## The device's interface

The local API and the names of the device's properties are Zendure's, described
in its [zenSDK](https://github.com/Zendure/zenSDK).

## Go modules

The binaries are built with the modules of [`go.mod`](go.mod); no source of
them is in this tree. Their licences are in the modules, and `make licenses`
refuses a dependency under a reciprocal or forbidden licence.

| Module | Licence |
| --- | --- |
| `github.com/SukramJ/go-bridgeui` | MIT |
| `sukramj.dev/go-ha-catalog` | MIT, its data tables Apache-2.0 |
| `sukramj.dev/go-hamqtt` | MIT |
| `sukramj.dev/go-mqtt` | MIT |
| `golang.org/x/sync` | BSD-3-Clause |
| `gopkg.in/yaml.v3` | MIT and Apache-2.0 |

## Trademarks

The add-on's icon (`addon/icon.png`) is the Zendure brand logo, from
[`home-assistant/brands`](https://github.com/home-assistant/brands)
(`custom_integrations/zendure_ha/icon.png`). It identifies the supported
hardware, remains Zendure's and is not covered by this project's licence.
"Zendure", "SolarFlow" and other product names are trademarks of their
respective owners. This project is not affiliated with or endorsed by any of
them.
