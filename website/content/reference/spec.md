---
title: The spec
description: The twelve wire-format specifications Straza publishes, what each one fixes, and how to prove an implementation against them.
pagetype: reference
weight: 60
draft: false
keywords: spec wire format policyset events scim
---


The Straza spec is twelve documents in the `spec/` folder of the repository that fix the formats other programs exchange with Straza. Read them when you build something that works with Straza without its code, such as a gateway, an agent kit or a provisioning pipeline. The HTTP routes under `/v1` are defined in `pkg/api/openapi.yaml`.

Each specification is a `SPEC.md` that uses the RFC 2119 keywords. Nine carry a JSON Schema: the hook profile, PolicySet, app manifest, events, file send, attestation, harness config, git grant and session token, whose schema covers the DPoP proof. All but the hook profile also carry at least three valid and three invalid examples. The folder is licensed Apache-2.0, while the server and the clients are AGPL-3.0-only, so an implementation you build from the spec stays unencumbered.

## The twelve specifications


| Specification | What it fixes | Who writes it and who reads it |
|---|---|---|
| [Agent governance hook profile](https://github.com/strazahq/straza/blob/main/spec/hook-profile/SPEC.md) | The one event format that every harness's own format is mapped to, the kinds of tools, the meaning of allow, deny and reason, and the Tier 1 and Tier 2 conformance levels. A decision's obligations list is always empty. The profile holds one mapping table per harness version, for Claude Code, Codex CLI, Gemini CLI and the Python agent kit. | `straza hook` implements it, and so does any third-party hook that claims Tier 1. |
| [PolicySet](https://github.com/strazahq/straza/blob/main/spec/policyset/SPEC.md) | The YAML policy document and how it is evaluated: deny-overrides combining, profile defaults, `require` predicates, `serverCheck`, glob, regex and argv matching with `${workspace}`, and the Rego escape hatch, which can only tighten a decision. | Policy authors write it. strazad validates, activates and compiles it, and every decision point evaluates it. The decision tables under `spec/conformance/decisions/` test the semantics. [PolicySet grammar]({{< relref "reference/policyset-grammar.md" >}}) lists every key. |
| [App manifest](https://github.com/strazahq/straza/blob/main/spec/app-manifest/SPEC.md) | The `App` document. Under `server` it holds an unchanged MCP registry `server.json`. Its `straza` block sets the runtime, credential, exposure, limits, the objects a server reaches and the git host it serves. The specification also fixes how a registry entry is imported. | App authors write it, and strazad parses it. The files under `spec/conformance/registry/` show the exact result of an import. Server authors read its objects section, or [Object marks for server authors]({{< relref "reference/object-marks.md" >}}) for the same rules on one page. |
| [Events](https://github.com/strazahq/straza/blob/main/spec/events/SPEC.md) | The CloudEvents 1.0 envelope, the subjects under `straza.audit.`, `straza.policy.`, `straza.revocation.`, `straza.apps.` and `straza.identity.`, the least that each type's payload carries, the hash-chain record and the client push channel. | strazad and the straza client produce the events. Sinks, SIEM consumers and chain verifiers read them. [Events and the audit record]({{< relref "reference/events.md" >}}) lists every type. |
| [File Send](https://github.com/strazahq/straza/blob/main/spec/file-send/SPEC.md) | How a tool call sends a file from the agent's machine: the file object that stands in the arguments in place of the path, the gateway's answer "send the file" and the second request with the call and the bytes. It also fixes how both sides read a file's type from its first bytes. | `straza mcp` describes and sends the file, `straza service` passes it on, and strazad checks it and sends it to the API. Any other client that sends files implements it too. [Send a file]({{< relref "guides/serve-mcp-apps/send-a-file.md" >}}) shows a tool that takes one. |
| [SCIM profile](https://github.com/strazahq/straza/blob/main/spec/scim-profile/SPEC.md) | The strict SCIM 2.0 subset an IGA tool uses with Straza: the resources, operations and filters, how roles appear as groups, and how `active: false` revokes access. | Your IGA tool is the client. strazad's SCIM server must pass every transcript under `spec/conformance/scim/`, which you can also use as request examples. |
| [Attestation](https://github.com/strazahq/straza/blob/main/spec/attestation/SPEC.md) | The check-in payload with the hashes of the binary, the managed config and each harness's hook wiring, the harness identity and the managed flag. It also fixes the levels `managed`, `advisory` and `none`, and how the server checks them at session start. A machine enrolled with a key checks in with a device id, a counter and a DPoP proof instead of a token. | The straza client measures and sends. strazad computes the level, and a policy may require a minimum. |
| [Session token](https://github.com/strazahq/straza/blob/main/spec/session-token/SPEC.md) | The claims of the Ed25519 JWT, its lifetime of 300 seconds, the refresh rules, the key discovery at `/.well-known/straza/jwks.json` and how revocation works. It also fixes `cnf.jkt` on a token from a key enrollment, the DPoP proof (RFC 9449) that every request with such a token carries, and the nonce rules. | strazad issues and verifies the token. A third-party gateway can verify it against the published keys, with no call per request. The straza client only carries it. |
| [Harness config](https://github.com/strazahq/straza/blob/main/spec/harness-config/SPEC.md) | The managed harness configuration the server renders and signs: the hook and MCP wiring for each harness and platform, exactly the bytes a managed install writes, its signing input and its verification rules. It also fixes how the expected hashes are published, and that removing a version's hash retires that version. | strazad renders and signs it at start, and `straza install --managed` writes it. The attestation check at session start shows a difference in the hook wiring. |
| [Git grant](https://github.com/strazahq/straza/blob/main/spec/grant/SPEC.md) | The short signed grant that lets a git resource server serve one fetch or one push of one repository: its header and claims, a lifetime of 120 seconds, how git smart HTTP carries it, with a DPoP proof from the machine's key on every request, and the order in which a resource server verifies it. | strazad issues it at `POST /v1/grants` after the same decision that a call of the server's git tool would get, and `straza service` holds it. A git resource server such as ghapp verifies it against the published session keys. [Git through Straza]({{< relref "guides/serve-mcp-apps/git-through-straza.md" >}}) sets it up. |
| [Policy snapshot](https://github.com/strazahq/straza/blob/main/spec/snapshot/SPEC.md) | The signed CBOR envelope that `/v1/snapshot` serves: the payload fields, the content-addressed id, the verification rules and the offline grace. | strazad compiles and signs it. Every decision point checks it against its pinned keys before using it. |
| [Canonical object documents](https://github.com/strazahq/straza/blob/main/spec/objects/SPEC.md) | The form in which you keep configuration objects in version control, today `kind: Role` and `kind: Removal`. Each uses names and no ids, sorts every list and states only the desired state, so it applies to another deployment too. It also fixes the bundle a draft reads: a YAML stream of App, Role, PolicySet and Removal documents that a person publishes as one change. | strazad serves the Role document at `GET /v1/admin/roles/{id}/export`, and `strazactl roles export`, the console and GitOps pipelines all read it there. Drafts read the bundle. |


Who may fetch the snapshot differs by profile, as [Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md#snapshot" >}}) shows.

## Marks for server authors {#object-marks}


An MCP server that reaches many separate objects with one credential, such as the repositories of an organization, can mark in its tool list which argument names the object and which tool lists the objects. An operator pins those marks under `straza.objects` in the app manifest, and each role on the server then says which objects it covers. [Object marks for server authors]({{< relref "reference/object-marks.md" >}}) is the full reference for the author of such a server.

## How a specification changes


Every specification is at `v1beta1` except three. The harness config and the git grant are at `v1alpha1`, so their shapes may still change with migration notes. The snapshot specification describes format 1, which has gained one optional field, `toolNames`. A JSON Schema with fixtures follows when the format number first changes.

Each document numbers or dates its revisions. Within one major version of Straza, these rules hold for every revision:

- A revision only adds. A field is never removed or renamed, and an optional request field never becomes required.
- Every change lands as one commit that carries the schema, the example and conformance fixtures and the version bump. The release notes name it.
- The new decoder still passes the previous version's fixtures.
- Parsers are strict and refuse fields they do not know. Upgrade strazad and then the clients before you write a document that uses a new revision's fields.

Changes made before the first public version are exceptions, and each specification records its own. For example, a Rego module may call fewer built-ins, and the snapshot route requires a session token under the enterprise profile.

A change that refuses what an earlier release accepted is a break. It ships in a new major version, whose release notes name it, and the specification's changelog records it. Straza 2.0.0 has five breaks, all in the attestation specification. Each refuses a check-in or an enrollment that an earlier revision accepted:

- The straza client enrolls a person's machine and checks it in only with a key the machine holds. A machine enrolled with the bearer device credential of the 1.1.x client is refused at its next check-in and refresh.
- Under the enterprise profile, a person's ID token alone no longer starts a session under a coding harness, and an AI agent's check-in needs a proof from its key. The default `governance.minSignIn` of `browser` also refuses a sign-in code, which the 1.1.x client used.
- An AI agent's check-in whose proof comes from a key other than the one its ID token names is refused.
- A check-in whose harness name, harness version or client version is longer than 256 bytes is refused.
- strazactl no longer signs in, so its enrollment, its check-in and its sessions are refused.

[Upgrade from 1.1.2 to 2.0.0]({{< relref "guides/operate/backup-and-upgrade.md#upgrade-from-112-to-200" >}}) says what each break asks of an operator.

Since 2.1.0, strazad refuses a NUL character in check-in, enrollment and key proof fields. That counts as a fix, because a straza client never sends one and Postgres already failed most such requests.

Release 2.4.0 is an exception, a minor version with breaks. A straza client older than 2.2.0 does not send the input of a file, web fetch or subagent call, so strazad denies such a call when it needs an approval. strazad also refuses Straza approver app builds below 29.

## Validate a document


`strazactl spec validate` checks a document of one of four kinds, `policyset`, `app`, `event` or `role`. It needs no server. It reads a role document as a draft does, without the checks that need the server. The other three validators agree with the JSON Schemas on every example except those marked `INVALID (semantic)`, which the schema admits and the validator refuses. If you use only the schemas, check those rules yourself.

{{< command terminal="Terminal" purpose="any machine" >}}
```sh
strazactl spec validate policyset -f rules.yaml
```
{{< /command >}}

{{< see >}}`rules.yaml: policyset OK`. For a document the validator refuses, the command prints why and exits with status 1. It stops at the first refused file, and an event prints its first reason only.{{< /see >}}

## Prove a hook implementation


A hook implementation proves Tier 1 conformance with `strazactl spec conformance`. Pass your hook's command with `--cmd`, and the runner replaces `{policy}` with the path of the conformance policy set. Your hook must enforce that policy set, which holds the standalone profile's defaults. The command below tests Straza's own client, which passes.

{{< command terminal="Terminal" purpose="any machine" >}}
```sh
strazactl spec conformance --cmd "straza hook --conformance-policy {policy}"
```
{{< /command >}}

{{< see >}}One `PASS` line per case, then a line that ends with `(Tier-1 conformance PASS)`, then a note.{{< /see >}}

The runner replays the published cases, which cover the Claude Code, Codex and Gemini dialects and the Python kit. For each case it sets `STRAZA_HARNESS`, writes the payload to stdin and reads your hook's answer. It checks how your hook encodes the decision, that deny reasons reach the agent and that malformed input fails closed.

The suite cannot see what a hook adds to the agent's context at session start or how it spools audit records, so your own tests cover those two. The reference hook in `spec/conformance/tier1/hello-hook/`, about 150 lines of standard-library Go, passes it too.

Tier 2 is any MCP client that reaches tools through the gateway. It needs nothing from the spec beyond the session token, unless it sends files, which File Send describes.
