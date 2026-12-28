---
title: Machines and sessions
description: How a person's machine enrolls with a key that never leaves it, how each session gets a short-lived token, and how the kill switch revokes sessions and machines.
pagetype: explanation
weight: 70
draft: false
summary: >-
  A person enrolls a machine once by signing in through the browser, and the Straza service on it
  makes a key that never leaves it. Each session checks in with a proof from that key and gets a
  token that lives 300 seconds and renews while it runs. The kill switch revokes sessions, and
  the gateway refuses their next call.
noun: [agent, machine]
keywords: machine device enrollment enroll key session token check-in attestation kill switch revocation push stream lifetime
---


A session is one run of a coding tool or an [agent]({{< relref "concepts/identities.md#an-agent" >}}), and Straza decides every call in it under a short-lived token. To a tool, a coding assistant on a laptop and a worker deploying from CI look the same. Straza tells them apart because each session's token names its user, its machine, its coding tool and the session itself. Decisions, [approvals]({{< relref "concepts/approvals-model.md" >}}) and [audit records]({{< relref "concepts/evidence.md" >}}) can therefore be traced to those names, and you can end a single session or machine without touching the person's others.

## Enrolling a machine


A [person]({{< relref "concepts/identities.md" >}}) enrolls each machine once. The Straza service on the machine makes a new Ed25519 key and opens the person's browser at the sign-in page: your identity provider on enterprise, strazad itself on standalone. strazad registers the machine with that key only when the sign-in names the key and is at most 10 minutes old. Enrolling also pins the keys that verify each signed [policy]({{< relref "concepts/policy-model.md" >}}) snapshot, so the machine uses only policy that strazad signed.


A machine with no browser can sign in with a code instead. A code does not name the machine's key, so nothing shows which machine it was approved for. The enterprise profile refuses codes by default.


An enrollment lasts seven days from the sign-in that made it, in both profiles. Using the machine does not extend it. After that, strazad refuses the machine's check-ins and says why, and the person enrolls again with a new sign-in. An admin can change the seven days in strazad's configuration. [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md" >}}) has the steps.

## The machine key


The key never leaves the machine. The service keeps the private half in its own state directory and gives strazad only the public half and proofs signed with it. It also binds the enrollment to the machine's own identity, so the service refuses a key whose files were copied from another machine.


The check-in counter catches any other use of a copied key. Each check-in carries a higher number than the one before. When strazad sees a number at or below the last one it accepted, it revokes the machine and records the reuse on the audit chain.


Installed from a package, the service runs under its own account and keeps the key in a folder only that account and administrators can open. A program the person runs without administrator rights, their agent included, cannot read the key. By default enterprise refuses a key kept in the person's own account, and standalone accepts both.


The key proves which machine and enrollment a call comes from. It does not prove that a person acted, because an agent on that machine runs as the person. A held call that needs the person's own approval goes to a phone or browser they enrolled, as [the security model]({{< relref "evaluate/security-model.md" >}}) explains.

## A session and its token


When a coding tool starts a session, the straza hook asks the service to check in. The service signs a fresh one-time value from strazad and the next check-in number with the machine key, and sends hashes of its own install. strazad checks this proof against the registered key. It also checks its in-memory denylist, the person's status and the enrollment's deadline. Then it rates the install, resolves the person's [roles]({{< relref "concepts/roles-and-access.md" >}}) and issues a session token.


The rating is the attestation level, `none`, `advisory` or `managed`. Managed means that only an administrator can change the install, and that no file differs from a registered hash. By default enterprise starts no session below managed, and the [gateway]({{< relref "concepts/mcp-apps-and-the-gateway.md" >}}) checks that minimum again on every call. The demo stack lowers it to none. A session keeps the level it started with, so a renewal does not rate it again.


The token carries the user, the session, the machine, the coding tool, the attestation level, a hash of the roles, the policy snapshot and the thumbprint of the machine key. It is valid only with a fresh proof from that key, so a copied token alone is useless. It expires after 300 seconds. strazad checks it on every call without reading its database.


The service renews the token when a call arrives with 120 seconds or less left. An idle session's token expires. strazad closes a session after 600 seconds with no check-in or renewal, and every session at 12 hours, renewed or not, so a stolen session token stops working by a known time. In both cases the next call starts a new session with the machine key, and the person does nothing.


When the token runs out and strazad cannot be reached, the enterprise profile refuses every governed call at once. A strazad outage therefore stops its agents for as long as it lasts. Standalone keeps deciding from its last signed policy for 15 more minutes.

## An agent with its own identity


An agent with its own identity, such as a worker in CI, enrolls no machine, because no person signs in for it. The Straza service on its machine holds one of two credentials. With the agent's key it gets an ID token from strazad. With a client secret, in a file only the service can open, it gets one from your identity provider. It reuses the ID token until 30 seconds before it expires.

The service checks the agent in with the ID token and a fresh proof from a key it holds for the agent. Every session of the agent is bound to that key. [Headless agents]({{< relref "guides/govern-an-agent/headless-agents.md" >}}) sets one up.


Replacing or removing the agent's registered key ends every running session of the agent at once. strazad also refuses an ID token issued for the old key, so the agent's next session needs the current one.

## The kill switch

{{< diagram name="kill-switch" caption="Disabling an identity ends its sessions on every machine. A machine whose Straza service holds the session's push stream learns of it at once. Any other machine learns of it when strazad refuses the session's next audit upload or renewal." >}}


The kill switch is any of these actions. Each one reaches every strazad replica over the event bus.

- Revoking a session interrupts it while its push stream is open. The coding tool's next session start opens a new session, which must pass every check-in rule again.
- Disabling or locking a user ends every session of that user on every machine, and refuses new check-ins until someone lets the user back in. A deactivation from your IGA over SCIM does this too.
- Revoking a machine ends its enrollment, and the person's other machines keep theirs.


At the gateway, strazad refuses a revoked session's next call at once, from its in-memory denylist. On the machine, the service holds a push stream for each session. While it is open, the revocation arrives as a push, and the service denies every later call in the session. The project's budget from the revoke to that push is under two seconds at the 99th percentile, measured by `test/load/probe_kill.go`.


When the stream is down, the machine learns of a revoke later:

- With the next audit upload, seconds after a recorded call, for a disabled user or a revoked machine.
- At the token's renewal, at most about 180 seconds after it was issued, for a single revoked session. The service then starts a new session by itself, and the coding tool goes on.
- Also at the renewal for any revoke, while no upload gets through.

On standalone, a machine that cannot reach strazad adds its 15 minutes of offline grace.

{{< details summary="What strazad does on a deactivation" >}}

In one database transaction, strazad marks the user disabled and writes the revocation and its event for the other replicas. It then adds the user to its in-memory denylist, pushes the revocation to the user's sessions and marks each of them revoked. Every other replica replays the event into its own denylist. On the machine, the push marks the session revoked. A renewal refused for a revoked user does the same, and the service never retries it. The deny says that the session was revoked and that a disabled user's check-in is refused until an administrator re-enables it, and tells the agent to inform the user and stop.


A reactivation from your IGA lifts only the revocations your IGA made. A lock placed in the console therefore remains, and the refused lift is recorded on the audit chain. Revoked sessions stay revoked.

A SCIM deactivation also removes the following, and a reactivation does not bring it back:

- The person's machine enrollments and approver devices. The person enrolls again.
- An agent's registered key. An admin registers it again.
- The user's own credentials on MCP servers, their OAuth grants and pasted tokens. The user connects those servers again.

When the Entra sync or a Straza admin disables a user, the enrollments, devices and key stay. An admin's disable also keeps the credentials.


The disable and the reactivation each leave an identity record on the audit chain that shows which authority acted. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#sessions-and-the-client" >}}) lists every bound on this page. The [kill-switch runbook]({{< relref "guides/operate/kill-switch-runbook.md" >}}) has the steps for each action, and [Credentials and sessions]({{< relref "security/credentials-and-sessions.md" >}}) follows a session from start to end.
{{< /details >}}

{{< next "concepts/mcp-apps-and-the-gateway.md" >}}
