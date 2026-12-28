---
title: Compliance mapping
description: Which NIS2 Article 21(2) measures and ISO/IEC 27001:2022 Annex A controls Straza supplies evidence for, and the mechanism behind each one.
pagetype: reference
weight: 40
draft: false
keywords: compliance iso 27001 nis2 controls mapping ai act evidence
---


Straza can supply evidence for the NIS2 Article 21(2) measures and the ISO/IEC 27001:2022 Annex A controls below, and each row names the mechanism behind it. The mappings make no compliance determination for your organization. NIS2 duties, an ISO/IEC 27001 management system and AI Act obligations depend on the organization, the system and its use, so use the mappings as input to that assessment.

[Known limits]({{< relref "security/known-limits.md" >}}) lists what these mechanisms leave with you, so read it beside this page.

## NIS2, article 21(2)


| Measure | What Straza gives you |
|---|---|
| (a) risk analysis and security policies | Agent permissions are versioned PolicySet documents, compiled into signed snapshots, so you can prove which policy was in force at any decision. |
| (b) incident handling | A disable in your IGA ends every session of the user, one session can be revoked alone, the audit chain can be verified on demand, and login events support an investigation. |
| (c) business continuity | Stateless replicas, self-validating tokens that survive a restart, and specified fail-closed behavior when the server is unreachable. |
| (d) supply chain security | Which tools each role can see and call, sandboxed tool containers, and upstream credentials injected server-side so a third-party model never holds them. |
| (e) security in development and maintenance | Straza governs the agents that write code: a deny-by-default enterprise profile, interpreter tagging, and attestation-gated tokens on developer endpoints. |
| (f) effectiveness assessment | Conformance fixtures replay against the engine, a simulation answers what a call would do, and the audit chain supports control testing. |
| (g) cyber hygiene and training | Every Claude Code, Codex and Gemini session starts with a sentence that tells the agent how to act on a deny. A deny from a rule carries the reason the rule's author wrote. Training and its records remain yours. |
| (h) cryptography | Ed25519 signatures on tokens and snapshots, TLS 1.2 or newer, server secrets encrypted at rest, and a session signing key that rotates. A machine's enrollment is bound to a key that `straza service` keeps on the machine, and every request with a session token from it carries a fresh signature by that key. |
| (i) human resources and access control | Joiners, movers and leavers arrive over SCIM 2.0, and deprovisioning cascades at once. Roles carry tools and policy, and assignments can be time-boxed. A role can cover only some objects of a server, such as some repositories, and your IGA reads that line from the role's group. A role's holders can also come from its group in Entra, and a member removed there loses the role at the sync's next pass, unless the removal guard holds a large removal for an admin. Where Straza takes people or agents from Entra, joiners and leavers arrive from Entra instead, with records that name no actor. |
| (j) MFA and secure authentication | Enterprise sign-in is delegated to your identity provider over OIDC, so its MFA applies. Attestation adds a check of the install the client reports. A person's key enrollment ends at a sign-in deadline, 7 days by default. |
| Article 23 incident reporting | Timestamped CloudEvents with principals, forwarded by sinks that deliver at least once. Straza provides the evidence, and the report is yours. |


For (a), a PolicySet is a YAML document you keep in version control. Activation compiles every active set into one snapshot whose id is a hash of its content and whose signature the client verifies before enforcing it.

For (b), these actions run the same cascade: a SCIM deactivation, a disable in Entra where Entra owns people or agents, and a disable, a lock or a delete by an admin. The cascade:

- writes a revocation record
- revokes every active session
- puts the identity on the denylist of every replica
- pushes to the enrolled machines
- writes one identity event on the audit chain, which counts the revoked sessions

A SCIM deactivation, a disable in Entra and an admin's delete also remove the user's own OAuth grants and pasted tokens, with one audit record per grant.

These are authentication events on the chain:

- a sign-in to the console, an AI agent's sign-in and a break-glass sign-in
- a refused sign-in, such as one with a wrong password, and a refused check-in
- the end of a session that its person signs out, that an admin revokes, or that reaches its idle or lifetime limit

A machine's key enrollment is an identity event instead. Its later session starts leave no login record, and neither does an enrollment whose ID token or key proof does not verify. An authentication event carries the source address and user agent when a client connection produced it, so a session that ends at its idle or lifetime limit carries neither.


Under (c), tokens are verified locally from cached keys. A client keeps deciding from its verified snapshot for at most the configured grace period, and then denies everything. That period is zero in the enterprise profile.

Row (d) rests on the gateway, which builds each role's catalog on the server. A tool container runs read-only, with all capabilities dropped and no network, unless the manifest sets `sandbox: none`, which turns all of these off. The injected credential is passed by environment variable name, so it never appears in an argument list.

Under (e), the enterprise profile denies a local tool that no rule allows, and it tags a call of an interpreter so that policy can deny or classify it. With the enterprise default, Claude Code, Codex CLI and Gemini CLI get a session token only from a check-in whose reported hashes match the registry.

The hook on a machine where the agent can run anything is advisory and not a security boundary. An MCP server that a user adds to a harness outside the gateway is that user's responsibility. The part of this row that holds against a hostile agent is therefore the gateway.


Row (g) rests on the sentence the agent reads at session start and on the reasons a deny carries. [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) quotes both. strazad writes the sentence into every check-in answer, and the hook hands it to the agent before the first prompt. It tells the agent to pass a deny on to its user, to follow its reason and not to work around it. Straza delivers no training content.

On the screen of Claude Code and Codex the person also sees one line that names the user and the server, and says when the conversation is recorded. A run without a screen, such as `claude -p` or `codex exec`, shows no such line.

For (h), a session signing key is rotated in two phases. The new key is staged, and no replica signs with it until every replica holds it. The previous key is then retiring, which means it still verifies until every credential it signed has expired.


strazad can bind a machine's enrollment to an Ed25519 key that stays on that machine. Every session token minted from that key carries the key's thumbprint as `cnf.jkt`. Every request with such a token must carry a fresh DPoP proof (RFC 9449), which the key signs over the request and a nonce from the server. A copied key-bound token therefore works nowhere else.

The straza client enrolls only this way. Its key and every token it holds stay in `straza service`, which runs on Linux, macOS and Windows. When the service runs under its own OS account, the AI agent, which runs as the person, can neither read the key nor use a copied token. A service started with `STRAZA_HOME` runs as its caller, which is custody `user`, and an AI agent's key carries no custody, so keep an agent's service under its own account.

An AI agent's sessions are bound the same way when it checks in through `straza service`, by a proof from the service's key. An agent's check-in without a proof still gets a bearer token under the standalone profile, and the enterprise profile refuses it. Register the key that `straza service` makes for each agent with `strazactl users nhi-key set`, and rotate every client secret that sat in an agent's environment.

The client's old bearer device credential is retired, and strazad refuses it at enrollment, at check-in and at refresh. A session of an older client on a person's machine therefore ends within 300 seconds, and each refusal is one `straza.audit.authn` login failure.

Under (i), an assignment carries `valid_from` and `valid_to`, and an expired one stops counting at the next role resolution.

Row (j) has two gaps. The standalone profile authenticates with passwords hashed with bcrypt, and passkeys for it are on the [roadmap]({{< relref "project/roadmap.md" >}}) and not shipped. In both profiles the break-glass account signs in with a password at the server's own emergency page, outside your identity provider's MFA, and every use of it lands on the audit chain as an alarm.

On every call the gateway checks the attestation level in the token against the configured minimum.


Row (j) also rests on the sign-in deadline of a key enrollment, `governance.signInMaxAge`, 7 days by default in both profiles. The time counts from the sign-in at the identity provider that the enrollment used, the ID token's `auth_time`, or from the enrollment when the token carries none. Use never renews it. Past the deadline strazad refuses the next key check-in and the next refresh of a key-bound session, so a session ends within one token lifetime, 300 seconds, of the deadline, even inside its 12 hours.

A browser sign-in, which the enterprise profile requires by default, asks the identity provider to authenticate the person again, and strazad refuses it when its `auth_time` is older than 10 minutes. A sign-in code has no such check. Whether the identity provider asks the person to authenticate again there depends on its own session policy.

NIS2 and ISO/IEC 27001 ask for a defined and enforced period and name no number. NIST SP 800-63B-4 sets 24 hours at AAL2. When your policy follows AAL2, lower the setting and set your identity provider's reauthentication period to match.

AI agents and service accounts have no such enrollment, and prove themselves at every session start.

## ISO/IEC 27001:2022 Annex A


Annex A of ISO/IEC 27001:2022 lists the controls an organization selects for its management system. These are the ones Straza produces evidence for.

| Control | What Straza gives you |
|---|---|
| A.5.3 segregation of duties | Only a person publishes a draft from the drafts routes, and with `admin.secondPerson` on, a draft whose check lists a risk needs someone other than its author to publish it. An admin API token's direct writes still publish in one request, unless that setting is on and their check lists a risk. A refusal for want of a second person is on the audit chain. |
| A.5.15 to A.5.18 access control and rights | Your IGA feeds the roles. An assignment is written by an admin, your IGA, a role's group in Entra or, for the first administrators, strazad itself. Any assignment can be time-boxed, and deprovisioning cascades. Each assignment through a role's group in Entra that starts or ends leaves one audit record with the origin `entra`, and so does each person or agent that Entra creates, disables or enables. An agent's sponsor comes from Entra only when Entra lists exactly one person Straza has, and an agent without one leaves a record that says why. |
| A.5.16 identity management | People, AI agents, service accounts, sessions and devices are records you can list and revoke over the admin API and strazactl. A member of a role's group in Entra is matched to a Straza user by the Entra object ID. Where Entra owns people, Straza creates a user for a member who has none, and a match by sign-in name links only an active person who holds no Entra object ID yet. Where Entra owns agents, an agent is matched by its agent identity's object ID only, never by a name. |
| A.5.17 authentication information | Passwords hashed with bcrypt, admin API tokens stored as SHA-256 hashes and shown once, server secrets encrypted at rest, and a one-time bootstrap password. strazactl keeps no credential of its own and runs only on an admin API token that a person mints with a scope and an optional expiry, so no admin credential sits on a machine unless someone puts a token there. A token minted without an expiry works until it is revoked. Values in a server's manifest, its env entries included, are stored in plain text, so a credential belongs in the server's secret (`strazactl apps secret set`) and never in the manifest. A person's key enrollment keeps its private key in `straza service` on the machine and lasts until a sign-in deadline, 7 days by default. On the enterprise profile `governance.minCustody` by default refuses a machine key that the client reports as kept in the person's own account. That report is not a proof, and an AI agent's key carries none. |
| A.5.19 to A.5.23 supplier relationships | MCP servers are third-party suppliers: an admin installs each manifest, and the credential broker keeps the supplier credential on the server. |
| A.8.2 to A.8.5 privileged access and secure authentication | Deny by default, role-scoped tool visibility, attestation-gated tokens, per-call checks at the gateway, per-area admin scopes, and a per-server admin role that every MCP server names. On a server that pins an object type, no call runs before the gateway checks its object, and only a role on every object can use a tool that can reach every object. A session token from a key enrollment works only with a fresh proof from that key. |
| A.8.9 configuration management | Managed installs are root-owned on Linux and macOS. On macOS the hooks run `/opt/straza/bin/straza`, and the Straza package for macOS refuses to install while accounts other than root can change a folder on that path. On Windows `straza install --managed` locks the managed folder to administrators, and the client trusts it only while no other account can change it. At session start the server checks the hook wiring against hashes it registers itself, and checks the binary and the configuration only against hashes an admin registers with `strazactl attestation add`. |
| A.8.15 and A.8.16 logging and monitoring | An append-only hash chain, every admin mutation attributed to its actor and credential, authentication events, Prometheus metrics, and an enterprise audit queue that makes a decision wait when it is full. The note on A.8.16 below covers the records it can still lose. On a tool that names its object, a call that reaches the object check records the object on allow and on deny, and each listing that changes a server's object list is recorded. |
| A.8.19 installation of software on operational systems | The straza client installs from a deb or rpm package on Linux, an MSI on Windows amd64 and a signed and notarized pkg on macOS. The release's cosign-signed checksums file covers each one. Every package runs `straza service` under its own OS account and wires no harness. The note on A.8.19 below says which binary each package holds, which SBOM lists its modules and which signatures are still missing. |
| A.8.24 cryptography | Ed25519 for tokens and snapshots, TLS 1.2 or newer, secretbox encryption of server secrets, and a two-phase rotation of the session and client assertion keys: staged, active, retiring, retired. DPoP proofs (RFC 9449) by a key the machine holds bind a key-bound session token to that machine. |
| A.8.26 application security requirements | A server that names its objects to Straza makes three promises that Straza cannot check, and the documentation states them. A tool that the server's pinned declaration leaves out counts as reaching every object. |
| A.8.28 secure coding | gosec in the lint job and govulncheck in the CI workflow on every pull request, and invariants pinned by tests that fail the build when broken. |
| A.8.32 change management | A change to a server's manifest, roles, access rows or policy sets over the admin API, strazactl or the apps directory is a draft. strazad checks the draft against live state, and its publish is one transaction whose audit records all name the draft. A server's object declaration and every covers line a person writes change the same way. |


For A.5.17, strazad hashes an admin API token before it stores it, and the credential of your IGA's SCIM client is such a token. On the standalone profile, the first boot logs the passwords of the bootstrap administrator and the break-glass account once, as warning lines, so every copy of that log holds them until they change.


For a key enrollment, strazad stores only the public half of the key and its thumbprint. Each check-in raises a counter. A counter at or below the last one accepted means the key was also used from a copy of the machine, such as a cloned VM or a restored backup. strazad then revokes the device and writes one `straza.audit.identity` record with the action `device.key.reused`.

Under A.8.5, strazad refuses a key-bound session token that arrives without a valid proof. The refusal is one `straza.audit.authn` record with the action `proof` and the outcome `failure`, which is the signal that someone tried a copied token. A proof whose nonce is missing or stale gets the nonce challenge instead, a 401 with a fresh nonce and no record.

Under A.8.2 to A.8.5, `admin.roleAreas` maps a role to scopes of the form `area:read` or `area:write` over the areas that [Delegated admin]({{< relref "guides/operate/delegated-admin.md" >}}) lists. Among them is `drafts`, whose `drafts:read` and `drafts:write` open config drafts. Admin API tokens carry the same scopes, so an auditor can read the chain without access to identity or policy.

You can also delegate one server. Every MCP server names one role when it is registered, and a holder of that role administers that server and no other. The people who run an MCP server therefore need no admin role over the whole install. Both kinds of admin leave the same audit records.

For A.8.15, every admin mutation on the chain names who acted and through which credential, whether a login, a session or a named admin API token. A change the admin plane refuses is on the chain too, with who tried, the route and the reason. A read, a list or a search of recorded conversations is on the chain as well, with who read and whose text they got.


Under A.5.15, A.5.18 and A.8.3, a role's access row on a server that pins an object type says which objects the role covers: every object, or objects named one by one. The people who administer that server write the line in a draft. Your IGA assigns and certifies the role as it does any other, and reads the line from the role's read-only `covers` attribute.

Once a call passes the tool check and the rate limit, the gateway checks its object against the roles the caller holds. This happens before the policy engine decides, and the gateway refuses a call that no held role covers. Its record names the object and the roles it checked. [The security model]({{< relref "security/security-model.md#the-object-boundary" >}}) describes the check and how it fails closed.


For A.8.26, [Objects]({{< relref "concepts/objects.md#where-objects-are-checked" >}}) states the three promises that every object declaration carries about what the server's tools touch.

Under A.8.32, the object list itself follows the source system without a draft, the way an assignment from your IGA does. A repository created later is covered at once by every role on every object. A renamed one stays covered by the roles that name it once a listing sees the new name. Each listing that changes the list writes an `apps.objects.list` record.


For A.8.9, a managed install reports hashes of its binary, its configuration and its hook wiring, and a reported hash that no registered row allows counts as tampering. The binary and configuration are checked once an admin registers their hashes. The hashes come from the client, so the `managed` level shows that the reported files match and does not prove which program reported them, as [Known limits]({{< relref "security/known-limits.md" >}}) records.


For A.8.19, the release job builds the packages of the straza client. `straza install --managed` never copies a binary on any system, and it refuses when it finds none at the package's path, or in the folder that `--bin-dir` names instead. Removing a package revokes nothing at the server, so retiring a machine ends with revoking its devices, as [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md#remove-straza-from-a-client-machine" >}}) shows.

On Linux there is one deb and one rpm package for each architecture. A package holds the same `straza` binary as the Linux archive of its architecture, whose SBOM lists the binary's modules. It installs `/usr/bin/straza`, the units of `straza service` with systemd's hardening, and the straza-service OS account, and none of its scripts runs `straza install`. Purging or erasing the package deletes the machine's keys, and `apt remove` keeps them for a reinstall. The packages carry no OpenPGP signature, and no apt or dnf repository serves them yet.

On Windows amd64 there is one MSI. It holds the same `straza.exe` as the Windows amd64 zip, whose SBOM lists the binary's modules. The MSI installs `C:\ProgramData\straza\bin\straza.exe`, locks `C:\ProgramData\straza` to administrators and registers `straza service` as the Windows service straza-service. A plain uninstall keeps the machine's keys, and `PURGE=1` deletes them. The MSI and the Windows binaries carry no Authenticode signature yet, as [Install]({{< relref "guides/operate/install.md#install-the-service-on-windows" >}}) shows.

On macOS every release from 2.0.0 carries the Straza package for macOS. The release job signs its binary and the pkg with the Developer ID of SynapTech s. r. o., has Apple notarize it and staples the ticket. Its binary is the `straza` of the darwin archives in every byte but the code signature, so their SBOMs list its modules. The release workflow proves this before it drafts the release, as [Supply chain]({{< relref "security/supply-chain.md#why-the-pkgs-binary-is-the-archives-binary" >}}) shows.

The pkg installs `/opt/straza/bin/straza` and refuses to install while accounts other than root can change a folder on that path. It runs `straza service` as the launchd daemon ai.straza.service under the hidden account _straza-service. `straza installer uninstall` keeps the Mac's keys, and `--purge` deletes them. Built from source without the administrator's own Developer ID, the package and its binary are unsigned and not notarized, as [Install]({{< relref "guides/operate/install.md#install-the-service-on-macos" >}}) shows.

Under A.8.16, the enterprise profile makes a request wait when the in-memory queue is full. A call whose decision record cannot be queued within 25 seconds is refused, never runs and leaves no record. The outcome record of a gateway call that already ran waits only for what the call's own allow record left of those 25 seconds. It is then dropped and counted in `straza_audit_dropped_total`. [Known limits]({{< relref "security/known-limits.md" >}}) lists the loss of audit records as a limit, and [the security model]({{< relref "security/security-model.md#audit-records-can-be-lost" >}}) names each case in which a record can still be lost.

A.8.28 rests on a test store that counts database reads and fails the build when a request path gains one.


For A.5.3, the drafts publish route refuses an admin API token and an AI agent whatever they hold, so a draft a pipeline writes waits for a person. An admin API token keeps its direct writes, and each one is a one-item draft that publishes in the same request. A token that holds `apps`, `identity` or `policy` at write therefore still changes objects without waiting. [Who may draft and publish]({{< relref "guides/changes/who-may-draft.md" >}}) shows who may write a draft and who may publish one.

With `admin.secondPerson: true` in `straza.yaml`, a draft whose check lists a risk cannot be published by anyone who wrote it, minted the token that wrote it, or sponsors the agent that wrote it. These changes raise such a risk:

- a change that widens access, which includes a covers line that makes a held role reach more objects
- a server removal
- an AI agent's draft that loosens a policy set binding that same agent or widens that agent's own reach

While the setting is on, a direct admin write whose check lists a risk is refused to every caller until it goes through a draft. Both refusals leave an `admin.refused` record that names who tried.

Assignments stay immediate under the setting. A role nobody holds can therefore be given ungated access and then assigned, and the approval of assignments in your IGA closes that path.

The setting also does not cover a credential of the person that an agent can read on that person's machine. An unexpired ID token, for example, publishes as that person. strazactl keeps no login there, because it runs only on an admin API token, which the drafts publish route refuses.

A server's pause, its secrets and every assignment stay immediate operations, so an incident response never waits.

Under A.8.32, the draft is the change request and its publish the change record. `draft.publish` names the publisher, the proposer, the resulting snapshot and the risks confirmed. When the publisher accepted an AI agent's draft that loosens a policy set binding that agent, `agentLoosened` names the set. Every record the publish writes carries the draft's number, and `strazactl drafts revert` undoes a publish through a new draft.

A file in the apps directory proposes a draft that a person publishes. Deleting the file proposes the server's removal the same way, so the directory never changes a live server by itself. [Propose and publish a change]({{< relref "guides/changes/propose-and-publish.md" >}}) walks a draft from start to publish.

## The EU AI Act


There is no AI Act product certification. Conformity for a high-risk system is mostly the provider's own assessment, and a vendor who says a product makes you compliant is overclaiming. Straza is a deterministic system of rule matching, token cryptography and hash chains. No shipped binary performs model inference, the classify mode is a heuristic, and the audit sentinel is rule-based detection. The Act's duties therefore fall on your agents and their models and not on this software.


When your agents do fall under the Act, Straza gives you records and controls to build on for its duties:

- Every session is bound to a person or a governed AI agent, so there is a record of whom an agent acted for.
- The hash chain logs every governed call with its command, arguments, decision and policy snapshot.
- An approval gate puts a named person's approval in front of a specific action.
- The kill switch stops an agent from the identity system.
- A sink keeps the record for as long as you decide.

An approval gate is an oversight control, and it does not make an agent's output human. The approval is only as human as the approver's credentials. An AI agent that can use an admin credential of its person, such as an admin API token left in its reach, can revoke that person's phones. With the person's sign-in it can then pair a device of its own and decide the requests that person may decide.

Everything on the provider's side is yours: risk management, technical documentation, conformity assessment and registration. Straza supplies evidence for these processes and does not replace them.
