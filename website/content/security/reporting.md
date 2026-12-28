---
title: Reporting a vulnerability
description: Where to report a vulnerability in private, what a useful report holds, what happens after you send it, and what is in scope.
pagetype: reference
weight: 30
draft: false
keywords: vulnerability report disclosure security contact advisory
---


Report a vulnerability in Straza privately, through [GitHub private vulnerability reporting](https://github.com/strazahq/straza/security/advisories/new) or by email to security@straza.ai. Do not open a public issue, because a bug in Straza can let an agent do what its operator forbade. For the same reason, reports take priority over feature work.

This page describes the policy in [SECURITY.md](https://github.com/strazahq/straza/blob/main/SECURITY.md), and that file wins if the two differ.

## What a good report contains


- The component: `strazad`, `strazactl`, the `straza` client or one of the published wire-format specifications.
- Its version or commit, which `strazad version`, `strazactl version`, `straza version` and the server's `/version` route print.
- Steps that reproduce the problem.
- What you think an attacker gains, such as a bypassed decision, an exposed credential or a forged record. Use the terms of the [security model]({{< relref "security/security-model.md" >}}) where you can.

A proof of concept is welcome. Test only against systems you own.

## What happens after you report


| When | What you get |
|---|---|
| Within 72 hours | An acknowledgment. |
| Within 7 days | A verdict with the reasoning: accepted, duplicate or not a vulnerability. |
| Target of 90 days | A fix or a documented mitigation, if the report is accepted. |

Severity sets the order of the fixes. The highest class is a kill-switch bypass, a policy-decision bypass, credential exposure to an agent, and snapshot or attestation forgery.

Disclosure is coordinated. You agree a publication date with the maintainer, who then publishes a GitHub Security Advisory that names the fixed versions. It credits you unless you decline.

## Scope


The invariants on the security model page define the scope. A violation of any of these is in scope and serious by definition:

- Decisions fail closed.
- No upstream tool credential reaches the agent's machine.
- Policy snapshots are signed.
- Audit is asynchronous.

These are in scope too:

- A bypass of the MCP gateway.
- Switching off or going around the hook of a managed install without root.
- A bypass of a deny that the documentation claims is covered at the hook.

Two things are not vulnerabilities by themselves. Interpreter indirection, such as a script the agent writes and then runs, can get past the hook, which is a documented limitation with layered mitigations. A user-mode hook is advisory and not a security boundary, so a way around it does not count either.

Report at once any mismatch between the published checksums or signatures of a release and its artifacts.

## Supported versions


The latest minor release of the current major receives security fixes. Older releases get fixes only for critical severities, on a best-effort basis.

## See also


[Supply chain]({{< relref "security/supply-chain.md" >}}) explains what a release ships with and how to verify it. Other bugs and feature requests go to GitHub issues, and anything else to hello@straza.ai, as the [support]({{< relref "project/support.md" >}}) page says.
