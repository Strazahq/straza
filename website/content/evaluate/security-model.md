---
title: The security model
description: What Straza stops, where it holds against an agent that tries to get around it, what it relies on and what it does not cover.
aliases:
  - /concepts/trust-model-and-non-goals/
pagetype: explanation
weight: 30
draft: false
summary: >-
  Straza assumes that an agent can be turned against you. Such an agent cannot get around the
  gateway or the hook of a managed install, because the decision, the policy and the credentials sit
  where it cannot change them. Straza relies on your role assignments, on the operating system
  and on the key file of strazad.
keywords: security model trust model threat model boundary advisory hook managed install gateway sandbox trusts non-goals no AI Claude Code managed settings MDM Intune Jamf
---


An agent runs with the shell, the files and the credentials of the person or the workload behind it, and a model can be persuaded to use them. So Straza treats the agent as the party it defends against, and it decides each action outside the agent's process.

## What Straza defends against


| The attack | What Straza does about it |
|---|---|
| A prompt turns into a destructive command. | [Policy]({{< relref "concepts/policy-model.md" >}}) denies the command or [holds it for a person]({{< relref "concepts/approvals-model.md" >}}) before it runs. |
| An agent reads an API key from its environment. | The [credential]({{< relref "concepts/credentials.md" >}}) of an MCP server stays in strazad, encrypted at rest. The gateway adds it to an allowed call and never returns it. |
| An agent calls a tool that its roles do not include. | The gateway lists only the tools the session's roles grant, and it answers `unknown tool` for every other one. |
| An agent removes the hook from its coding tool. | On a managed install only root or an administrator can change the hook, and strazad checks the install's hashes each time a session starts. |
| Someone copies a session token from a laptop. | The token of a session on a machine lives 300 seconds and works only with a proof from that machine's key. The system service keeps the key under its own OS account. |
| Someone swaps the policy on its way to a machine. | The client uses a policy snapshot only after it has verified strazad's signature, with keys it pinned at enrollment or took from the managed configuration. |
| A copy of the database leaks. | Stored credentials and the signing keys are encrypted with a key file that is not in the database, so a copy taken on 2.3.0 or later cannot sign a token or a policy. |
| An agent floods a server with calls. | The gateway limits each session, by default to 20 calls a second on a remote or REST API server, and all sessions of one user to five times that. Each replica counts on its own. |
| Someone changes a log after the fact. | Every [audit record]({{< relref "concepts/evidence.md" >}}) is linked to the previous one in a hash chain, which `strazactl audit verify` recomputes on your machine. A sink you configure keeps a copy off the box, where a database owner cannot rewrite it. By default it omits conversation text. |
| An agent rewrites the policy that governs it. | An agent can propose a change only as a [draft]({{< relref "concepts/drafts.md" >}}), and a person publishes it. |
| A person leaves, or an agent must be stopped. | Disabling the user in your IGA or in Straza revokes every session and refuses new ones. |

## Which lanes an agent cannot get around


Straza checks actions in three lanes. An agent cannot get around these:

- The gateway, for an MCP server whose credential lives only in Straza. The decision, the tool list and the credential stay with strazad.
- The hook of a managed install, unless the agent has root or a person starts Gemini CLI [without its system settings]({{< relref "security/known-limits.md#a-person-can-start-gemini-cli-without-its-system-settings" >}}).
- `straza exec` in the sandbox image, for programs outside the allowlist. None starts without a decision.

A hook that a user installed and `straza exec` on an open machine are for trying Straza. An agent can get around both, and by default an enterprise server gives them no session. [What each lane stops]({{< relref "evaluate/what-each-lane-stops.md" >}}) says what counts as a finding and how to test each lane.

A server a person adds to their own coding tool never reaches the gateway. The hook denies its calls unless a rule allows that server. Its credential sits on that machine, so register in Straza every MCP server that needs one.

{{< details summary="The sandbox image, the Python kit and the console" >}}

`straza exec` decides the command it is given and none of the programs that command starts. In the sandbox image only `straza`, the wrapper shell, the agent's interpreter and a short allowlist keep their execute bit. Every other file loses it at build time, and a file that keeps it fails the build. With the documented runtime flags the root filesystem is read-only, every writable mount is noexec, all capabilities are dropped and no process can gain privileges.

A binary on the allowlist runs without a decision, and so does anything the interpreter computes. A tool whose arguments must be enforced therefore belongs behind the gateway.

The stock image's sessions reach only the attestation level `advisory`. By default an enterprise server refuses them until you give the image's service container a [managed configuration]({{< relref "guides/operate/best-practices.md#run-each-agent-in-its-own-pod" >}}). The shipped compose file leaves the image's network routable, so the container reaches strazad on the host. With `internal: true` on that network and only strazad attached, the agent reaches only strazad and its own Straza service. [Hookless processes]({{< relref "guides/govern-an-agent/hookless-processes.md" >}}) shows how to run the image.

The Python kit uses the hook's decision path. It governs the tool calls a framework routes through it, but not the computation inside the process.

The gateway sees MCP calls, and the git fetches and pushes that go through a Straza grant.

The console and the self-service page can start a session below the attestation minimum, so an admin can always sign in. Such a session cannot call MCP tools, because the gateway checks the minimum on every call.

strazactl needs no session. It runs on an admin API token that a person mints. Whoever holds that token can use it until it expires or is revoked, as [Credentials and sessions]({{< relref "security/credentials-and-sessions.md" >}}) explains.
{{< /details >}}

## What Straza relies on


- Your IGA, Entra groups or an admin assigns each role to the right people.
- The operating system keeps a managed install's root-owned files safe.
- strazad's key file, `secret.key`, stays apart from the database and its backups. Whoever has both can sign any token and any policy.
- The connection to strazad is protected by TLS. Enterprise warns on plain HTTP, and no setting skips certificate checks.
- A client tells the truth about its install and how it keeps its key. strazad checks the report against its registry, but cannot see which program sent it.
- Whoever registers an MCP server is trusted with its manifest.
- Your device management leaves Straza's hooks in place. Claude Code reads only its highest managed settings source, so your own settings belong in `managed-settings.d`, as the [Claude Code]({{< relref "guides/govern-an-agent/claude-code.md#install-the-hook-wiring" >}}) guide shows.

## What Straza does not cover


- Straza does not see an action outside the three lanes.
- Straza does not decide a program's own computation. For a script an agent wrote, it decides the interpreter call, which a rule can deny or send to the [classifier]({{< relref "guides/write-policy/classify.md" >}}).
- Root on a machine controls every process on it, the hook included.

[Known limits]({{< relref "security/known-limits.md" >}}) names the limits that stay with you, and [The security model in depth]({{< relref "security/security-model.md" >}}) explains each mechanism.

{{< next "evaluate/what-each-lane-stops.md" >}}
