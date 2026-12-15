---
title: Changelog
description: List what changed in each release.
seo_title: "Straza release notes: what's new in each version"
seo_description: "What changed in each Straza release: 2.5.0 turns a REST API into an MCP server from its OpenAPI file and runs each migration in one transaction, 2.4.0 records how each MCP call ended."
pagetype: reference
weight: 20
draft: false
keywords: changelog releases versions release notes versioning
---


Straza keeps its changelog in [CHANGELOG.md](https://github.com/strazahq/straza/blob/main/CHANGELOG.md) at the root of the repository. Its Unreleased section lists what the main branch carries since the last release, and each release has a section of its own. The release notes of each version tag live on the releases page at https://github.com/strazahq/straza/releases.

## Latest release


The latest release is [Straza 2.5.0](https://github.com/strazahq/straza/releases/tag/v2.5.0), a minor release. You can add a REST API as an MCP server from its OpenAPI file, and Straza adds the credential to each request, so no agent sees it. strazad now runs each migration in one transaction and refuses a second strazad on the same SQLite database. It migrates its database, and every replica has to run 2.5.0 before you add the first REST API server. [Upgrade from 2.4.0 to 2.5.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-240-to-250" >}}) lists the steps in their order.

Before it came [Straza 2.4.0](https://github.com/strazahq/straza/releases/tag/v2.4.0), a minor release. It records how each MCP call through the gateway ended, and the Overview shows the last 7 and 30 days. An approval of a file, web fetch or subagent call now covers only the call the approver saw. The release also limits the size of requests and the memory they may hold. strazad migrates its database, and before it listens it writes a type into every audit record. It refuses approver app builds below 29, so update the approvers' phones to the Straza approver app 0.1.30 first. [Upgrade from 2.3.0 to 2.4.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-230-to-240" >}}) lists the steps in their order.

2.4.0 followed [Straza 2.3.0](https://github.com/strazahq/straza/releases/tag/v2.3.0), a minor release. It syncs with Microsoft Entra ID directly over Microsoft Graph, and Entra assigns a role when you add a person or an agent to that role's group. The release also encrypts the session and snapshot signing keys in the database with `secret.key`, and limits how fast a session and a user can call a remote MCP server. strazad migrates its database, and every replica has to stop before the first 2.3.0 replica starts. [Upgrade from 2.2.0 to 2.3.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-220-to-230" >}}) lists the steps in their order.

2.3.0 followed [Straza 2.2.0](https://github.com/strazahq/straza/releases/tag/v2.2.0), a minor release. It lets an AI agent call an MCP server as its own Microsoft Entra agent identity and fixes enrollment and sign-in through Entra. The console now writes rules for MCP servers on people's own machines and for harness tools that Straza does not classify. [Upgrade from 2.1.0 to 2.2.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-210-to-220" >}}) lists the steps in their order.

2.2.0 followed [Straza 2.1.0](https://github.com/strazahq/straza/releases/tag/v2.1.0), a minor release. It adds the `straza__whoami` tool and pinning a server's objects in the console, withholds an MCP server's reply that holds the credential Straza injected, and bounds slow and oversized requests. Its wire changes are additive, so 2.0.x clients keep working against it.

2.1.0 followed [Straza 2.0.1](https://github.com/strazahq/straza/releases/tag/v2.0.1), a security and bug-fix release. Interpreter rules now apply to `straza exec`, the standalone database is readable by its owner only, and calls that a classify rule allows run again.

2.0.1 followed [Straza 2.0.0](https://github.com/strazahq/straza/releases/tag/v2.0.0), a major release. strazad 2.0.0 refuses the machines that a 1.x `straza` client enrolled and the sign-in of a 1.x `strazactl`, so every governed machine gets a new client and every person enrolls again. [Upgrade from 1.1.2 to 2.0.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-112-to-200" >}}) lists the steps in their order. Its notes list the changes, name each break of a wire format, and link the steps that verify your download.

Before 2.0.0 came [1.1.2](https://github.com/strazahq/straza/releases/tag/v1.1.2), a bug-fix release, [1.1.1](https://github.com/strazahq/straza/releases/tag/v1.1.1), a security update, and [1.1.0](https://github.com/strazahq/straza/releases/tag/v1.1.0), the first public release.

## How versions are numbered


Straza uses separate versions for its binaries, API, and wire formats:

| Version | Where to find it |
|---|---|
| Binary | Run `strazad version` or request `/version`. Builds between tags include the commit count and short hash. |
| Admin API | Read `info.version` in `pkg/api/openapi.yaml`, the source of the [API reference]({{< relref "reference/api.md" >}}). |
| Wire format | Read the version and revision in the relevant [specification]({{< relref "reference/spec.md" >}}). |

Use the binary version when reporting a problem. Check the format revision when writing a document that an older client must read.


Within one major version, a change to a wire format under `spec/` is additive. A field is never removed or renamed, an optional request field never becomes required, and a change lands as the schema, its example and conformance fixtures and the version bump in one commit, the release notes name it, and the previous revision's fixtures still pass against the new decoder. The cost sits with rollout order, since parsers are strict: a document that uses a block from a newer revision is rejected by an older client, so clients roll before such a document is written.

A change that refuses what an earlier release accepted is a break, and the release that carries it is a new major version. Straza 2.0.0 is such a release. Its five breaks are all in the check-in and enrollment of the attestation specification, whose changelog records each one. Its release notes name each one, and [The spec]({{< relref "reference/spec.md#how-a-specification-changes" >}}) lists them. The refusals of a NUL character added on 2026-11-04 ship as fixes, and the same page says why.

## How to read a release note


A release note opens with the platforms the archives and the Linux packages cover and the two commands that verify the checksums file and your download, then names the container image tag for that version, and links the quickstart. The archives, `checksums.txt`, its signature and certificate, and one software bill of materials per archive are attached below the note. From 2.0.0 a release also attaches the deb and rpm packages, the Windows MSI and the macOS pkg, and its note names them. [Supply chain]({{< relref "security/supply-chain.md" >}}) explains what each artifact is and how to reproduce the binaries from source, and [Install]({{< relref "guides/operate/install.md" >}}) walks the verification.
