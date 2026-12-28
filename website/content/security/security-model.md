---
title: The security model in depth
description: For a security reviewer or an auditor. The boundaries a call crosses, the eleven invariants with what each one costs, and the mechanism behind five limits.
pagetype: explanation
weight: 10
draft: false
summary: >-
  Six boundaries stand between an agent and your systems, from the agent's machine to the audit
  record. Eleven invariants hold the design, and each one has a cost that this page names. Five limits are explained with
  their mechanism and with what you can do today.
keywords: security model invariants threat residual risk fail closed known limits
---


Straza protects the actions an agent takes under an identity. A session does only what its roles allow, every decision leaves a record that cannot be edited in place, and a revoked identity is refused. [The security model]({{< relref "evaluate/security-model.md" >}}) gives the short answer, and this page gives the mechanism behind it.

## The boundaries, in the order a call crosses them



### The agent's machine

A managed install keeps the configuration and the hook wiring in root-owned system paths, and the package installs the binary where only an administrator can change it. An agent without root therefore cannot switch the hook off. On such an install `straza service` runs as a system service. It decides each call under its own OS account and keeps the person's key and sessions out of reach of the person's processes. A hook that a user installed can be removed by the agent, and by default an enterprise server gives such an install no session.

The client measures the hashes of its files. When a session starts, strazad compares them with the hashes registered for that coding tool, which by default cover the hook wiring alone. A mismatch or a missing measurement makes the session attest as `none`, and under the enterprise default that means no token.

Each refresh keeps the level the session started with, so a change made during a session shows at the next session start. Under a lower minimum, such as the standalone default, a policy can still require the `managed` level for a sensitive role. The hashes are the client's own report, as [The attestation level comes from the client](#the-attestation-level-comes-from-the-client) explains.

### The hop to strazad

Session tokens and admin API tokens cross this hop, so use TLS or a network you trust. strazad serves TLS 1.2 or newer from a certificate pair you give it, and no setting skips certificate verification. The enterprise profile warns at boot when it serves plaintext.

The standalone profile binds its main listener to 127.0.0.1:8420 and gives no such warning, so add TLS when you bind it to a routable address. Unless `server.approverTLS.autoMint` is false, it also serves the phone approver routes on port 8443 on every interface, with a self-signed certificate it creates in the data directory. [Hardening]({{< relref "security/hardening.md" >}}) covers both listeners.

### The server

strazad verifies the session token against its own signing keys, an in-memory denylist and the attestation minimum, all without the database. The decision runs over a compiled policy snapshot in memory, and the roles come from a cache filled at check-in. After a restart that cache is empty and the token alone cannot prove roles, so strazad reads the session, its user, its device and its roles from the database once and serves the call. If a check refuses the session or the database cannot be reached, strazad tells the client to check in again.

### The gateway's hop to an MCP server


This boundary needs no code on the agent's side. Straza stores the credential a tool needs with its server, encrypted at rest. strazad adds it by name to the upstream request, or to the environment of a `command` or `oci` server. The credential never appears in a process's arguments or in an answer to a client. A server that needs a credential and has none fails closed.

Straza refuses to dial a link-local, cloud metadata or unspecified address. The enterprise profile also refuses a loopback address unless `apps.allowLoopbackUpstreams` is true. Both rules hold for a remote server, and for the base address, the token address and an upload address of a REST API server. Straza follows no redirect at these three REST addresses, so its credential reaches only the addresses a person reviewed. Any other internal address in a manifest is the administrator's to review, because Straza has no egress allowlist per MCP server yet.

An upload address is one that the API hands out for a file. Straza sends no credential there. The reviewed manifest must name the host, and this API must have handed out the address in answer to an earlier call of the same person or agent.

An MCP server that a person adds to their own coding tool never reaches the gateway. The hook decides each of its calls and denies them unless a rule allows that server, and on Claude Code a managed install loads only the servers in Straza's own file. Only Straza's own server may be named `straza`. A call to a server of that name goes on to the gateway only when strazad listed the tool to that window, and the hook denies it otherwise. A program that opens a connection through the machine's Straza service and copies the name of a listed tool still passes. Such a server's credential sits on the person's machine, so register every server that holds a credential in Straza.

### The sandbox image

The sandbox image is for a process without a hook. Its path holds the shim, the governed shell and the agent's interpreter. Every other file loses its execute bit at build time, and the build fails if one survives. The root filesystem is read-only, the writable mounts are noexec, capabilities are dropped and no process can gain privileges.

Two things in the image run without a decision. One is what the interpreter computes, because the interpreter is the agent. The other is a binary on the allowlist, so a rule on a tool's arguments holds only for a tool that is absent from the image.

The shipped compose file leaves the container's network routable. To make the boundary hold, use an internal network with only the agent, its Straza service and strazad on it.

### The record

Every decision is written to a hash chain after it is made, and [Audit records can be lost](#audit-records-can-be-lost) lists the cases where a record does not arrive. A sink you configure keeps a copy of every event off the box, where a database owner cannot rewrite it. [Evidence and audit]({{< relref "concepts/evidence.md" >}}) explains the chain and what it can and cannot prove.

## The object boundary


A server whose one credential reaches many objects, such as every repository of a GitHub organization, can pin an object type. Each role's access row on that server then says which objects the role covers. The gateway enforces that row on every `tools/call` to the server, both on `/mcp` and on the server's own endpoint.

The check runs after the tool check and the rate limit and before the policy engine. It reads the pinned declaration, the caller's held roles and this replica's copy of the object list from memory, so it adds no database read. A call that no held role covers is refused with a reason. It never reaches policy or a person's approval, and it leaves one `straza.audit.mcp` record that names the object and the held roles that bind the tool.

### How the gateway reads the object

The gateway reads the object from the one argument the declaration names. It refuses arguments that:

- contain bytes that are not valid UTF-8
- repeat a key at any depth
- nest deeper than 128 levels
- carry the argument a second time under a spelling that differs only in case
- send the argument as anything but a string

Each refusal removes a way for the server to read another value than the gateway did. The gateway then looks the value up byte for byte, with no trimming, case folding or decoding beyond JSON's own, so a spelling the list does not hold is an unknown object.

### What happens when the gateway cannot vouch for a state

Every such state narrows access:

- An access row on a pinned server without a covers line covers nothing, and a draft refuses to publish one. The gateway leaves out a row whose covers line it cannot read, and the server log shows an error.
- A listing that fails, runs out of time or goes over a limit changes nothing, so the last good list stays, and the server's tab shows the reason.
- With `apps.objects.enabled` false, no listing runs and only a role on every object may call a tool that names an object, so turning the check off never widens access.
- A call that names an object the list does not hold gets the same refusal as an object no held role covers, so an agent cannot learn which objects exist. It also asks for one new listing of the server. Straza lists a server at most once a minute this way. A new repository therefore reaches the list in about two minutes if the refused call comes again after that minute, and otherwise at the next 10-minute listing.
- A tool the pinned declaration does not name counts as reaching every object. So does a tool whose live mark is now stricter than the pinned one, names another type or no longer parses, until a person publishes the change.
- When a published change gives the server another type, listing tool or set of kept attributes, its list starts over and Straza lists it again at once. Until that listing lands, a role that names its objects is refused.

### What the server receives

The server receives the arguments that the gateway checked, as the agent sent them. Straza never rewrites them into a canonical copy, because that would change how numbers are written. The refusals above make sure that the raw bytes mean one thing to every reader. On a call that waits for a person's approval, Straza first takes out the justification field the approval asked for.

When a role that names its objects grants a call, Straza adds the object's id from its list as `params._meta["ai.straza/object-id"]`. A server that keeps ids can then refuse a call on an object that was deleted and made again since the last listing. A call through a role on every object carries no id. Straza drops the `_meta` an agent sends, so that key always comes from Straza. The server's listing credential goes only on the session Straza opens for the listing, never with an agent's tool call.

### What the grant binds

The role that grants a call is the first held role by name whose covers line covers the object, and the audit record and the credential broker both name it. An approval binds the object's type and value, so a ticket approved for one repository never runs a call on another, and the gateway checks coverage again when the ticket is used. The audit record of a call on a tool that names its object carries the object's type, reach, value and id. It leaves out the attributes that a listing keeps.

Only the gateway holds this boundary. The hook on the agent's machine never runs the object check, and a server a person adds to their own coding tool gets none. Register in Straza every server whose objects matter. The boundary also rests on three promises the server makes about what its tools touch, which [Objects]({{< relref "concepts/objects.md#where-objects-are-checked" >}}) states.

## The invariants and what each one costs


| Invariant | Mechanism and cost |
|---|---|
| No decision reads the database | Decisions run on a compiled snapshot in memory, and tokens are verified locally. Only the first call of a session that a replica does not hold reads that session from the database. The cost is lag: a policy change reaches a client at its next check-in or on a push. |
| Session tokens validate themselves, and revocation is pushed | A token lives 300 seconds and is signed with Ed25519, and a revocation goes to an in-memory denylist on every replica. The cost is a window: a machine whose push stream is down learns of a disabled user or a revoked device with its next audit upload, and of a revoked session at that session's next renewal. |
| Audit is asynchronous | A decision's record goes through an in-memory queue to the database. A crash can lose the newest records, and on enterprise a full queue makes decisions wait and then refuses them. |
| The data plane is stateless | Any strazad replica can serve any session. A replica that does not hold a session reads it from the database once and serves it, and every replica needs the same `secret.key`. |
| Upstream credentials never reach the agent | The gateway adds the credential to the call, and no API returns it. A tool that needs a credential therefore works only through a reachable gateway. |
| Every decision fails closed | An unknown state is a deny with a reason. An outage of strazad therefore stops every enterprise agent within five minutes. |
| Enforcement artifacts are tamper-evident | A managed install is root-owned, and its hashes are checked when a session starts. It needs administrator rights to install. |
| Snapshots and releases are signed | Clients verify each snapshot against keys pinned at enrollment or by the managed install, and releases are signed with cosign. A new snapshot key means that every machine pins the keys again. |
| The spec is the contract | Every wire format is in the published specification and changes with a version bump. Parsers are strict, so you upgrade clients before a policy uses a newer block. |
| The binary stays single and static | CGO is off, SQLite is pure Go and the message bus runs inside strazad by default. The cost is a narrower choice of libraries. |
| A process runtime never carries a caller's credential | The manifest parser and the resolver both refuse a per-person credential on a `command` or `oci` server. A server that needs each person's own token runs as a `remote` or `rest` server or on that person's machine. |

Each fold below gives the mechanism and the cost of one invariant in full.

{{< details summary="No decision reads the database" >}}

Decisions use the compiled snapshot, and authentication uses locally verified tokens. A native tool of the built-in straza MCP server, such as the approval and drafting tools, reads and writes only its own records by id, after the decision to run it. The test suite counts every kind of database access, and its build fails when someone adds a kind without counting it.

The cost is lag. A policy change is a new snapshot that clients adopt at their next check-in or on a push. A server restart empties the in-memory cache, so strazad reads each session from the database once, at its next call.
{{< /details >}}

{{< details summary="Session tokens validate themselves, and revocation is pushed" >}}


Each session token lives 300 seconds and is signed with Ed25519. strazad verifies it against a cached key set that carries the staged, active and retiring keys, so a rotation started with `strazactl signing-keys rotate session` locks nobody out. Every replica holds the new key before any replica signs with it, and the old key verifies until every credential it signed has expired.

The signing keys sit in the database, encrypted with `secret.key`. A copy of the database taken since the first start of 2.3.0 therefore signs no token. An older backup holds the session key unencrypted, which matters until that key is rotated.

Revoking a session, a user or a device writes a record and adds the target to an in-memory denylist on every replica. A session entry is never lifted again.

The cost is a window. The gateway refuses the revoked token at once, but the hooks on the machine learn of it in one of these ways:

- With the push stream connected, a revocation lands in under two seconds on the [demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}). `straza service` holds one stream for each live session.
- With the stream down, a disable or lock of the user or a revoke of the device arrives with the next audit upload. An upload follows every recorded call within seconds while strazad can be reached.
- A revoke of one session, and every revoke when no upload gets through, arrives at the first call that renews the session, once 120 seconds or less of the token remain. For a session that keeps working, that is at most about 180 seconds after the token was signed, in both profiles.

Only a standalone service whose renewal cannot learn the server's judgment adds its offline grace, up to 1,200 seconds after the token was signed. That happens when strazad cannot be reached or answers with a server error, or when something in front of it answers instead. [Credentials and sessions]({{< relref "security/credentials-and-sessions.md" >}}) follows a machine's credential from enrollment to lockout.
{{< /details >}}

{{< details summary="Audit is asynchronous" >}}

Server decisions enter an in-memory queue with room for 4,096 records before strazad writes them to the outbox in its database. A write that fails is tried again three times. After that, `governance.auditBackpressure` decides what happens to the record.

Under `block`, the enterprise default, strazad keeps trying the record for as long as the database cannot take it. When the queue is full, a new decision waits up to 25 seconds for room and is then refused with a reason, so no decision runs before its record is in the queue.

Under `drop-with-counter`, the standalone default, the record is counted in `straza_audit_lost_total` and logged with its type and id. A record that the full queue cannot take is dropped and counted in `straza_audit_dropped_total`.

When strazad stops, it ends the event streams of connected clients and waits up to 10 seconds for the requests still running and up to 12 seconds for its background workers, both at the same time. It then writes what the queue holds for up to 5 seconds before it closes the database. Give it 30 seconds to stop, which leaves room above the 22 seconds a full stop can take. The cost is that a record can be lost in the cases that [Audit records can be lost](#audit-records-can-be-lost) lists.
{{< /details >}}

{{< details summary="The data plane is stateless" >}}


Any strazad replica can serve any session, and sticky routing is only an optimization. When a session reaches a replica that has not seen it, the replica reads the session, its user, its device and its roles from the database once. It runs the same checks as when a session renews, and serves the request. If a check refuses the session or the database cannot be reached, the replica tells the client to check in again. Every replica mounts the same `secret.key`, and one that holds another key refuses to start.
{{< /details >}}

{{< details summary="Upstream credentials never reach the agent" >}}

The gateway adds the credential, and no API returns an upstream secret to a client. The tests scan the bytes an agent can see for the credential. When an MCP server answers with the credential Straza injected for the call, whole or encoded, the gateway withholds the reply. The agent reads a refusal, and the audit chain gets a deny record and a critical `credentialEcho` verdict. A tool listing or a view that holds the credential is not served either.

The agent's own Straza credentials do sit on its machine. The key and the session tokens sit with `straza service`, under its own OS account where it runs as the system service. strazactl keeps no login, so an admin credential sits on a machine only when someone puts an admin API token there. A person mints such a token in the console with a scope and an expiry. It is a bearer credential, and whoever holds it acts with its scope until it expires or is revoked, so never put one where an agent runs as you. [Credentials and sessions]({{< relref "security/credentials-and-sessions.md#what-sits-on-disk" >}}) shows what sits on disk.

The cost is that a tool with a credential works only through a reachable gateway, since there is no way to hand the agent the secret for an offline call.
{{< /details >}}

{{< details summary="Every decision fails closed" >}}

An unknown state is a deny that carries a reason the agent can read and act on.

The clearest cost shows in an outage. While the server is unreachable, `straza service` keeps deciding from its verified snapshot for at most `governance.offlineGraceTTL` past its token's expiry. This offline grace is 15 minutes in the standalone profile and zero in the enterprise profile, as [the profile comparison]({{< relref "reference/standalone-and-enterprise.md#offline" >}}) shows. Then every governed action is denied with the words `session token expired`, the age, and the advice to try again in a minute, then check the network and run `straza doctor`.

A bad deploy of strazad in an enterprise deployment therefore halts every agent within five minutes. That is intended, so plan for it. strazad also refuses to start without the `secret.key` its database was sealed with, and that stops agents the same way.

The coding tool runs the hook, so the coding tool decides what happens when `straza hook` itself does not run. The Claude Code wiring sets `onFailure` to `block` on its PreToolUse entry. On Claude Code 2.1.295 and later a tool call is therefore blocked when the hook cannot start, is killed, times out or prints output Claude Code cannot read. A machine wired before the setting existed keeps its old entry until `straza install` runs again. Earlier Claude Code releases ignore the setting, and Codex and Gemini CLI offer none, so on them such a call runs unchecked.

Once `straza hook` runs, it denies on its own errors. A call blocked because the hook could not start leaves no Straza audit record, while one blocked after the hook was killed or timed out may already carry the decision Straza recorded.

Audit is the deliberate exception. On the agent's machine a decision goes on when the client's spool cannot take its record, in both profiles. On the server, a standalone decision proceeds when its record cannot be written, and an enterprise decision waits for room in the audit queue instead. A long database outage therefore stops enterprise decisions, as [Audit records can be lost](#audit-records-can-be-lost) explains.
{{< /details >}}

{{< details summary="Enforcement artifacts are tamper-evident" >}}

Managed installs are root-owned, and the hashes they report are checked against the registered set when a session starts. A mismatch produces the `none` level, for which the enterprise default refuses a token. Admin clients are exempt from that check-in minimum, so that an administrator can sign in before any hash exists. They run no install, so their sessions never rate `managed`, whatever the check-in claims. Under the enterprise default the gateway therefore refuses their tokens on the data plane, and the exemption cannot become a bypass.

The cost is operational. A managed install needs administrator rights. strazad registers the hash of the hook wiring itself and keeps the rows of older versions. Once an admin also registers the hash of the binary or the configuration, a client upgrade needs its new hashes in the registry before its sessions attest as managed again.
{{< /details >}}

{{< details summary="Snapshots and releases are signed" >}}

Each snapshot is content-addressed and signed with Ed25519, and the client verifies it against keys pinned at enrollment or by the managed install. A running session does not enforce a new snapshot that it cannot verify, or cannot store on its machine, for example on a full disk. It keeps governing with the previous one until the session time it held and the offline grace run out. Then its hooks deny every governed call until a fetch succeeds and the snapshot is stored. A session that cannot verify its snapshot at the start fails to start, so its hooks deny.

Releases are signed with cosign, and [Supply chain]({{< relref "security/supply-chain.md" >}}) says how to check one.

The cost is that a new snapshot key means pinning the keys again on every machine, because the pin is the trust anchor. A person runs `straza enroll` again, as [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md" >}}) shows, and on a managed install an administrator runs `straza install --managed --server <strazad URL> <harness>` again. No rotation withdraws an old key today. [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md#back-up-and-rotate-by-procedure" >}}) explains why.
{{< /details >}}

{{< details summary="The spec is the contract" >}}

The published specification defines every format that crosses a process boundary. A change ships as a schema, fixtures and a version bump together, named in the release notes, with the previous fixtures still passing. The cost falls on rollout order. Parsers are strict, so an older client rejects a policy document that uses a block from a newer revision, and you upgrade clients before you write the block.
{{< /details >}}

{{< details summary="The binary stays single and static" >}}

CGO is off in the Makefile and in the release pipeline, SQLite is pure Go, and the message bus runs inside strazad by default in both profiles. The push senders are written against the standard library and no cloud SDK. The cost is a narrower choice of libraries and the work of writing some of them by hand.
{{< /details >}}

{{< details summary="A process runtime never carries a caller's credential" >}}

A `command` or `oci` MCP server is one process with one identity. The manifest parser therefore refuses a per-person credential kind on those runtimes, and the resolver refuses it again whatever a stored manifest says. The cost is that a server whose upstream needs each person's own token runs on the `remote` or `rest` runtime or on that person's machine.
{{< /details >}}

## The enterprise profile refuses command servers


This rule holds only in the enterprise profile, and it is separate from the invariants above. A `command` server would be a child process of strazad with strazad's user, files and network. It could read `secret.key`, which encrypts every stored credential and the signing keys. The enterprise profile refuses that runtime wherever a server can be added, and never starts a `command` server that is already stored. The cost is that a server published only as an npm or PyPI package runs as its own service or pod and joins as a `remote` server.

Under the standalone profile `command` servers still run as strazad's own user, which trusts their code as much as Straza itself. [The profile comparison]({{< relref "reference/standalone-and-enterprise.md#command" >}}) shows both profiles side by side.

## The limits in detail {#known-limits}

[Known limits]({{< relref "security/known-limits.md" >}}) lists the limits that stay with you. The sections below explain five mechanisms in full, with what you can do today.

### An agent that holds its person's sign-in can still enroll an approval device in some cases


A decision signed by an enrolled phone or browser proves which device decided. It does not prove that a person acted.

Enrolling a device takes an enroll token. strazad issues one only to whoever is signed in as that person, on the self-service page or in the console. The person needs the role `straza-admin` or, for that kind of device, `straza-enroll-mobile` or `straza-enroll-browser`. No admin route or console screen enrolls a device in another person's name, and an admin API token cannot get an enroll token at all.

strazad stores the platform and the attestation that the enrolling device reports without checking them, so any program that makes a P-256 key can enroll as a phone.

Once you have a phone whose Straza approver app is build 39 or later and has called Straza after pairing, every new phone or browser of yours waits after it pairs. It cannot read or decide a request until you allow it on a phone you already have, with your fingerprint, face or screen lock. The new device shows a six-digit code, and you type that code on the phone, whose request never shows it. Type only the code of a device in your hand, and trust no name, because the new device chooses its own.

One new device waits at a time, or one for each strazad replica when several pair at the same instant, and one that nobody allows within 15 minutes is removed. A phone is removed only in the app on that phone or by an admin, so an agent with only your sign-in cannot remove it.

Five cases stay open for an agent that runs as you. The first four need your sign-in, which the agent has when it finds, for example, an unexpired ID token in a file you can read.

- You have no phone paired. The first device paired as you approves at once, so the agent can pair a key of its own first. That device then decides every request you may decide, including one the agent raised itself when the rule leaves the decision to you. If it enrolled as a phone, it can also allow or deny the devices you pair later, and you need an admin to remove it.

  You also count as having no phone if your only devices are browsers, or after an admin revoked your last phone. The same holds after your IGA tool deactivated your account over SCIM and it was enabled again, because that deactivation removes your devices. A device paired before you had a phone that can allow keeps approving, so ask an admin to check the list.
- Your phone has an older app. A phone below build 39 cannot allow a device, so your next device approves at once, as if you had no phone. The app in the App Store and on Google Play today is older than build 39. An admin sees the build of each phone in the list of approver devices.

  That build is the phone's own report. Whoever holds the phone's approver token can report an older one, and your next device then approves at once unless another phone of yours can still allow it. You see this in the audit record `approver.confirm-lost`, with the phone and both builds. The same token can also remove the phone, which writes `approver.revoke`.
- The agent keeps the waiting place taken. It can pair one device after another, so that you cannot pair a new one. Your phone shows each of them and you deny them without a code, but a denied device holds the place until its 15 minutes are over. An admin sees them in the list of approver devices and can end your sessions. When the admin revokes a waiting device, the place is free at once.
- The agent also holds an admin's access. With an admin's sign-in, or an admin API token that may revoke approver devices, it can revoke your phones and then pair its own key as your first phone.
- You approve from a browser. A browser you set up signs without asking you, so an agent that can use that browser decides with it. With your sign-in, the agent can also set up a browser of its own on the machine it runs on and show you its code on a setup page. When you type that code on your phone, you allow the agent's browser.

The standalone profile has a second way in. strazad is the identity provider there, so a credential that may set a person's password, such as an admin API token with the identity scope, can sign in as that person. On `straza.audit.admin`, the record `user.update` with `password` under `changed` names that credential, and the person's own password stops working. The enterprise profile closes this way, because your identity provider signs people in there and the built-in issuer signs in only the break-glass admin.

You can do this today:

- Pair a phone for every person who approves, before anything else. Update its app as soon as a build that can allow devices is in the stores.
- Set up no approver browser on a machine where an AI agent runs as that person.
- Keep every credential of a person away from their agents. Never put an admin API token in a shell profile, in a file an agent can read or in a terminal an agent shares.
- Give a token for a terminal the scopes the work needs and a short lifetime, and revoke it when the work is done. Issue few tokens with the identity area.
- `strazactl approvers list` shows every approval device with its owner and whether it waits to be allowed, and `strazactl approvers revoke` removes one that nobody recognizes.

### Manifest values are stored in plain text


strazad stores each MCP server's manifest as plain JSON. A value written into it, such as a fixed environment variable, an argument or an address, can therefore be read in any copy of the database. The server's lists and exports mask every environment value, every flagged argument and the user part, query and fragment of every address, which keeps them off screens and out of exported files.

A value that must stay secret belongs in the server's secret, which `strazactl apps secret set` encrypts, and never in the manifest. The [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) guide shows how to declare one.

Masking does not stop guessing. A person or a drafts token that can read a server but lacks `apps:write` can put a guess in a masked place, and a drafts check then shows whether it equals the stored value. This works for any value the secret scan does not flag, so never keep a secret in a plain-named environment value.

### A Rego module can run past its time limit


The Rego modules that apply to one decision share a time limit of 100 ms, and a decision whose modules run past it is a deny. The engine checks the limit between evaluation steps, so it cannot stop one built-in call that is already running.

A module may not call a built-in that reaches the network, the file system or the process environment, or one whose single call can run far past the limit. strazad refuses a policy set whose module calls `http.send`, `net.lookup_ip_addr`, `json.match_schema`, `json.verify_schema`, `opa.runtime`, `strings.render_template`, `rego.parse_module`, `graph.reachable_paths`, `bits.lsh`, `net.cidr_contains_matches`, `glob.match` or one of the six `graphql` built-ins.

An allowed built-in given a very large value, such as `regex.match` over many megabytes, can still finish seconds after the limit and use memory in proportion. The decision is then a deny.

On a workstation the hook reads what the coding tool sends with no size cap, and a call over 16 MiB is denied before Rego runs. The event carries the whole shell command and the whole arguments of an MCP tool call, so a module that runs `regex.match` over them can hold a very large call for seconds before it denies.

Review a Rego module as you would review code, and give the right to write policy only to people you would trust with that.

### The attestation level comes from the client


A managed install keeps the configuration and the hook wiring in root-owned system paths, so a person without administrator rights cannot change them. strazad compares the hashes the client reports with its registry when a session starts. It registers the hook wiring hashes itself, from its own rendering of the coding tool's configuration. The binary and the configuration count only once an admin registers their hashes with `strazactl attestation add`.

On Linux, macOS and Windows, `straza service` measures its own binary and the root-owned managed files itself, under its own OS account, and keeps the person's key and sessions out of reach of the person's processes. The hashes are still the client's report. A program that the person runs, with a fresh sign-in of that person, can enroll a key it keeps itself, report the `account` custody, send a check-in with the registered hashes and receive a `managed` session.

A harness for which strazad registers no hooks, such as `exec-wrapper` or `python-sdk`, is rated by its install alone. The client names its own harness. A process on a managed machine can therefore name one without hooks and be rated `managed`, even when the hash of another harness's hooks was changed or retired. The level describes the install. It is no defense against the person who uses the machine.

So `managed` shows that the client reports a managed install and that no reported file differs from the registry. It does not prove which program sent the report. Treat it as a guard against changed enforcement files, and never as the only thing between an agent and an action that must not happen.

### Audit records can be lost


A record can be lost in each of these cases:

| Case | What happens |
|---|---|
| strazad crashes, or is killed before its stop finishes, while records wait in its in-memory queue. A stop can take 22 seconds, so an orchestrator with a shorter limit, such as Docker with its default of 10 seconds, kills it too early. | Those records are lost, and nothing records the loss. |
| A request is still running 10 seconds after the stop began, such as a call held for an approval. | Its record may never be written, and nothing records the loss. |
| strazad is told to stop while a background worker, such as the key janitor or the session janitor, has changed the database and not yet written the record of that change. | strazad waits up to 12 seconds for the record. If the worker is still writing then, for example because the database does not answer, strazad logs one error line that says a record may be missing. A kill in that moment loses the record, and nothing records the loss. |
| An attempt to write a record ends without an answer from the database, for example after its 5 seconds, or when a pooler such as PgBouncer loses its connection to the database, and no retry settles it | The record may be stored or lost. `straza_audit_lost_total` counts it, and strazad logs one error line with its type and id that says so. Search the audit chain for that id |
| strazad stops before it can write the records left in its queue, 5 seconds after the requests have finished, for example while the database is down in the enterprise profile | Those records are lost, and strazad logs one error line with their count. That line is the only trace. `straza_audit_lost_total` counts them too, but the metrics endpoint has already closed, and the counter starts at zero in the next process |
| In the enterprise profile, a server decision finds the queue full for 25 seconds, or its client disconnects first | The decision does not run, and its client, if it still waits, gets a deny that says the database cannot be reached. Its record never enters the queue. strazad logs one fail-closed line with the request's correlation id and counts it in `straza_failclosed_total` |
| A gateway call to an MCP server ends while the audit queue is full, and under `governance.auditBackpressure: block` it stays full for as long as the record may wait, 25 seconds at most | The call's allow record gets no outcome record, and the agent still gets the answer. `straza_audit_dropped_total` counts the loss, and under `block` strazad logs one warning line with the call's id |
| strazad cannot write an admin, identity, authentication or approval record to its database | strazad tries once more under the same id, so a write whose answer was lost leaves no second copy. A record still not written is lost, and strazad logs one error line that names it and counts it in `straza_outbox_records_lost_total`, except an approver phone's refusal record, which the phone's next refused request writes again |
| The event bus NATS loses records it had confirmed before they reached the chain, for example when its node loses power, its volume is replaced or the audit stream is full | Every five minutes strazad compares its database with the audit log and sends the missing records again. They land at the end of the chain with their own time, and `straza_audit_resent_total` counts them. A record is lost only when the database lost it too, or when it is still missing after strazad sent it three times. strazad then logs one error line and counts it in `straza_audit_lost_total`. The database does not keep a verdict of the sentinel on its way to the bus, so a lost verdict is not sent again and nothing records the loss |
| The client spool cannot be written, for example on a full disk | The decision proceeds without a record. The client's background service counts each record it could not write, and `straza doctor` shows the count on the machine. The first upload after the service can write again reports the count to strazad, as `unwrittenRecords` in the `audit.dropped` record. The count is lost when the service stops before it can write again |
| The client spool is at its limit of 32 MiB while uploads fail or no session is live to upload with, one record is 3 MiB or larger, or the client's background service refuses a decide or capture call before it can record it | At the limit, the oldest unsent files of up to 3 MiB each are lost. In the other two cases, that one record or the record of that call is lost. The client counts the loss, `straza doctor` reports it on the machine, and the next upload reports it to strazad as one `straza.audit.tool` record with the event `audit.dropped`, which the client keeps sending until strazad takes it |
| A record is over 256 KiB of JSON when strazad writes it to its database, for example a hook command of hundreds of kilobytes. | strazad cuts the longest strings of the record until it fits. It marks each cut with the string's whole length and its SHA-256, so you can check a cut command against the client's own copy, unless the command held a NUL character. A record that still does not fit keeps only its main fields, as the fold below sets out. |

{{< details summary="Cases on the standalone profile, faults outside strazad and the exact cut of a large record" >}}
| Case | What happens |
|---|---|
| In the standalone profile, the first attempt to write a record and three retries 0.2, 0.4 and 0.8 seconds apart fail, for example while the database is down | The record is lost, `straza_audit_lost_total` counts it, and strazad logs one error line with its type and id |
| The database refuses the record itself on the first attempt and three retries, in either profile, which is a defect in strazad | The record is lost, `straza_audit_lost_total` counts it, and strazad logs one error line with its type and id that asks you to report it |
| The in-memory queue is full in the standalone profile | The record is dropped and `straza_audit_dropped_total` counts it |
| A record is over 256 KiB of JSON when strazad writes it to its database, for example a hook command of hundreds of kilobytes, whose record escapes each `<`, `>` and `&` into six bytes | strazad cuts the longest strings of the record to one common length at which it fits, each followed by `... (<n> bytes, sha256 <hex>)`, its whole length and the hash of the whole string, so you can check a cut command against the client's own copy. A command that held a NUL character is the exception, because strazad stores that character as the text `\u0000` before it cuts. The rest of each cut string is lost. A record that cutting cannot fit, such as one with thousands of paths, keeps only who acted, on what, the outcome and reason, and the command, workspace and arguments, each cut at 256 bytes the same way. Its other fields, the paths among them, are lost, and its `dataOmitted` gives the length and the hash of the whole record. A record over 256 KiB that holds more than 65,536 JSON values takes that form at once, without the cut, and so does a client record past the 65,536 values one upload decodes in full, whatever its length |
| A row in the database outbox is larger than the event bus's maximum message size, which happens only when an external NATS server's `max_payload` is below 256 KiB or a row was written to the database past strazad | The relay sets the row aside, so its record never reaches the chain or the sinks, and every later record is published. `straza_outbox_set_aside_total` counts it, and strazad logs one error line with its id, subject and size and the bus's `max_payload` |
| A client uploads a spooled record that names a session of another user or another device, an unknown session or a value that is not a session id | The server leaves the record out of the chain, because nothing proves who wrote it. For each session the upload names this way, the chain gets one `audit.refused` record with the uploader, the session named, the number of records, the first record's id and the reason, and the log one warning line. `straza_audit_refused_total` counts each record. The client spool has already deleted it with the rest of the batch |
| A client uploads more than 1000 records at once, which a straza client never does | The server refuses the whole upload with 413, stores none of its records and logs one warning line. The client keeps the records in its spool |

A full stop takes up to 22 seconds: up to 12 for the requests and the background workers still running, up to 5 to write the queue, and up to 5 more on SQLite while another process holds the database.
{{< /details >}}

Under `block`, the enterprise default of `governance.auditBackpressure`, strazad keeps each record in its queue until the database takes it. While the database is down, the queue fills after 4,096 records, which is about 7 minutes at 10 decisions per second or 41 seconds at 100. An allowed gateway call to an MCP server writes two records, which halves that time. Once the queue is full, each new decision waits up to 25 seconds for room and is then refused with a reason that says the database cannot be reached. No decision runs before its audit record is in the queue.

Each waiting decision holds a connection and memory, so strazad needs memory for 25 seconds of its peak decision rate. The Helm chart's limit of 512 MiB is reached above about 250 server decisions per second. strazad logs `audit queue waiting for the database` when it starts to hold the queue, one fail-closed line for each refused decision, and `audit queue moving again` when the database takes the record.

The decisions that ran before the queue filled have their records in memory only, so a stop or a crash during the outage loses them. A decision that still waits for room when strazad stops never runs. It is refused, or its connection closes when the process exits.

If you prefer that agents keep working, set `governance.auditBackpressure` to `drop-with-counter`, the standalone default. Decisions then go on, and the records that cannot be written are lost and counted.

Keep the database reachable, and watch these on the server and its clients:

- `straza_audit_dropped_total`, `straza_audit_lost_total`, `straza_audit_refused_total`, `straza_outbox_records_lost_total`, `straza_outbox_set_aside_total` and `straza_failclosed_total`.
- The error lines that name each lost record.
- Each `audit.refused` record on `straza.audit.tool`, which counts the refused spooled records that name one session, and the `audit batch:` warning line beside it.
- The `straza.audit.tool` records with the event `audit.dropped`, which name what each client lost, and the audit-dropped line of `straza doctor` on a client until its next upload reports the loss.
- `straza_sink_deadletter_total`, for sink deliveries that failed.

Verify the chain too. It cannot show a record that never reached it, so on the server these counters and log lines are the only trace of most losses. The chain itself holds only the losses that `audit.dropped` and `audit.refused` report.

Report anything that contradicts this page through [Reporting a vulnerability]({{< relref "security/reporting.md" >}}).
