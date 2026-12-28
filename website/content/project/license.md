---
title: License
description: The license terms Straza ships under.
pagetype: reference
weight: 50
draft: false
keywords: license agpl apache terms commercial copyright
---


Straza ships under two licenses. The server, the clients and the console are AGPL-3.0-only, so the platform stays open. Everything you embed in your own agent or implement against is Apache-2.0, so integrating with Straza stays free of copyleft. The agent skill bundle is Apache-2.0 too.

| Component | License |
|---|---|
| The server `strazad`, the `straza` client, `strazactl` and the console, and everything not listed below | [AGPL-3.0-only](https://github.com/strazahq/straza/blob/main/LICENSE) |
| `spec/`, the wire formats, schemas and conformance fixtures | [Apache-2.0](https://github.com/strazahq/straza/blob/main/LICENSE-APACHE) |
| `kits/`, the agent SDKs | Apache-2.0 |
| `pkg/`, the API contract and the client-facing types | Apache-2.0 |
| `adapters/`, the harness mapping tables | Apache-2.0 |
| `plugins/`, the agent skill bundle, including the copies the docs site serves from `/.well-known/` | Apache-2.0 |
| `.claude-plugin/marketplace.json`, the plugin catalog at the repository root | Apache-2.0 |
| The prebuilt connector `deploy/compose/eval-stack/midpoint/connectors/universal-rest-connector.jar` for the evaluation stack, a separate program | Apache-2.0, its own license, with the license and notice files beside it |
| The Straza approver app, in its own repository | Apache-2.0 |

## What the split means


The AGPL lets you run, study, change and share the platform. Section 13 covers a changed version that users interact with over a network: it must offer those users its corresponding source, at no charge, from a network server. A fork or a hosted derivative therefore stays open source, and wrapping a modified Straza in a closed service is not a way around it.

The Apache license covers the specifications, the kits, the API types and the adapter tables. It grants you a copyright license and a patent license to use, change and redistribute them, with the notices kept. It imposes no copyleft, so code that you write against them never inherits the AGPL. An independent implementation of the spec is welcome.


Running an unmodified copy inside your organization creates no obligation under either license. The AGPL's network clause applies to a modified version, and the rest of its terms govern conveying copies.

If the AGPL does not work for your organization, a commercial license is available. Write to hello@straza.ai for that, or for deployment and integration work.

## Third-party files


Third-party files keep their own licenses:

| Part | License | Where its text or notice is |
|---|---|---|
| `qrcodegen.js`, the console's QR encoder by Project Nayuki | MIT | In the file's own header |
| 18 interface components of the console, generated from shadcn/ui | MIT | In the LICENSE file beside them |
| The console's npm packages, the React runtime included | As each package declares | `/console/THIRD_PARTY_NOTICES.txt`, served by the console |
| The Go dependencies | As each module declares | `THIRD_PARTY_NOTICES.txt` in each release |
| Atkinson Hyperlegible Next and Atkinson Hyperlegible Mono, the typefaces of the docs site | SIL Open Font License 1.1 | `website/static/assets/fonts/OFL.txt` |

The console carries no other third-party source. Its manifest pins each npm package to an exact version, and its lock file pins the content hash.

Each release lists the Go dependencies in its software bill of materials. `THIRD_PARTY_NOTICES.txt` is in every archive, in every deb and rpm package under `/usr/share/doc/straza/`, and in the container image under `/licenses/`.

The licenses grant no right to use the Straza name or logo. [TRADEMARKS.md](https://github.com/strazahq/straza/blob/main/TRADEMARKS.md) says how they may be used.

Copyright 2026 Patrik Rovňak and the Straza contributors. Published by SynapTech s. r. o. under an exclusive license from Patrik Rovňak.
