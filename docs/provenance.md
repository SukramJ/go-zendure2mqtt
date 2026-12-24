# Provenance: where a fact and a file come from

go-zendure2mqtt states facts about systems it does not own: the units, the
Zendure cloud, Home Assistant and evcc. They end up in the property catalog, in
code comments and in these pages.

## Where a fact comes from

- **The unit.** The local API and the property names are those of Zendure's
  [zenSDK](https://github.com/Zendure/zenSDK); the
  scales and value codes are in [`zendure.yaml`](../zendure.yaml), which was
  checked against a SolarFlow 2400 AC.
- **The Zendure cloud.** The login follows
  [zendure-ha](https://github.com/Zendure/zendure-ha)
  ([THIRD-PARTY-NOTICES.md](../THIRD-PARTY-NOTICES.md)); how the broker behaves
  was observed in tests, not read in a specification.
- **MQTT topics** follow the
  [mqtt-smarthome 2.0 specification](https://github.com/mqtt-smarthome/mqtt-smarthome/blob/master/SPEC.md);
  a comment names its section.
- **Home Assistant.** A comment that describes what Home Assistant does names
  the file and the function in Home Assistant Core, and the release where the
  behaviour depends on it (`internal/coordinator/template_contract_test.go`).
- **evcc.** [`evcc.md`](evcc.md) names the evcc release it was tested against.

What cannot be checked against one of these is marked as not verified, or left
out.

## Where the files come from

1. The second line of a file's head names the project's authors, those of
   [`AUTHORS`](../AUTHORS). A file with a portion of another project names it on
   the same line, with holder and licence:

   ```text
   // SPDX-License-Identifier: MIT
   // Copyright (C) 2026 The go-zendure2mqtt Authors. Portions derived from <project>, Copyright <years> <holder>, <licence>.
   ```

   A portion is about five statements, members or table rows in the source's
   order that neither a protocol nor a required behaviour fixes; in doubt it is
   one.
2. A file, or a connected part of it, that follows a source file function by
   function says so in a comment of its own:
   `// Structure: parallel to <path> (<project>) — <reason>.`
3. Comments and pages are in this project's own words. Another project is
   described, not judged. A comment or a page says what holds and why, without
   the number of a working paper.

`script/headercheck` holds this with the tests: the heads, the notices in
[THIRD-PARTY-NOTICES.md](../THIRD-PARTY-NOTICES.md), the labels, and the
lists beside it (`works.tsv`, `unheaded.tsv`, `decided.tsv`, `labelled.tsv`). It
holds what a file says, not whether it says enough: a portion without a word of
it is found by comparing with the sources, which is a read.
