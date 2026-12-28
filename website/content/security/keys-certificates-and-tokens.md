---
title: Keys, certificates and tokens
description: Every key and token Straza holds, where it lives, how long it lasts, how to rotate or revoke it, and what a stolen copy yields.
summary: >-
  One server key signs every token Straza hands out, a second signs the policy every workstation
  trusts, and a sealing key opens both and every stored secret. A database copy without the
  sealing key mints no token and opens no credential. Back up the store with three files: the
  sealing key, the approver TLS pair and the WebPush key.
pagetype: explanation
weight: 17
draft: false
keywords: keys certificates tokens secrets signing key snapshot key sealing key approver tls webpush rotation revocation backup what a copy yields
---


An operator or an auditor reads this page to learn which keys and tokens Straza holds, what a stolen copy of each gives an attacker, and how to back up, rotate or revoke each one. One server key signs every token Straza hands out, a second signs the policy every workstation trusts, and one sealing key opens every secret the server stores. Everything else is a token those keys sign, a bearer secret the server keeps only as a hash, or a secret you brought from another system and rotate there.

Three files outside the store cannot be regenerated for free. They are the sealing key, the approver TLS pair that phones pinned, and the WebPush key that browser subscriptions are bound to.

## What signs what


The session signing key is an Ed25519 key in the `signing_keys` table with the purpose `session`. It signs the 300 second session token, the 7 day approver device token, the 10 minute login token of the built-in issuer, the 10 minute connect state and the 120 second git grant. Its seed is sealed under the sealing key before the row reaches the database. Every replica opens it at start, keeps it in memory and verifies locally, so no request path reads the store for a signature check.

Rotation is one command, `strazactl signing-keys rotate session`, and it runs in two phases so a replica never signs with a key another replica has not loaded. The previous key keeps verifying for 30 days after promotion, because a device credential that it signed for strazactl before strazad stopped issuing them must still verify to get the sentence that says why it stopped working. The wait follows `governance.deviceTokenTTL`, 30 days by default, and never drops below 30 days, the longest an approver credential of an earlier version lives. Because the database holds one active session key, replicas that start at the same moment against a new store sign with the same key.


The snapshot signing key is a second Ed25519 key in the same table with the purpose `snapshot`, its seed sealed the same way. It signs every compiled policy snapshot. At enrollment, `straza service` pins every public half the server publishes at `/.well-known/straza/snapshot-keys.json` into the enrollment record it keeps for that person. It verifies each snapshot against that pinned set before it decides with it, and refuses to enforce a snapshot it cannot verify.

The pin is what makes the key hard to rotate. A new key is unknown to every enrolled workstation until it enrolls again, and an old key stays trusted, as [the procedure section](#back-up-and-rotate-by-procedure) explains. Because the database holds one active snapshot key, replicas that start at the same moment against a new store sign every snapshot with the same key, and a workstation verifies it whichever replica it enrolled through.


The client assertion key is an RSA 3072 key in the same table with the purpose `client_assertion`, and it exists only once an administrator runs `strazactl signing-keys rotate client_assertion`. It signs the 30 second client assertion with which an agent's client gets a token at your identity provider (RFC 7523). When `identity.entra` is set, it also signs strazad in to Microsoft Graph, where Straza reads and writes the role groups. Whoever holds it can therefore sign in as any agent whose client trusts it, and as the Straza service app in Entra. The gateway needs such a token for each call to a server whose manifest sets `credential.agents: client_credentials`, at a provider whose `oauth.providers.<name>.clientCredentials` block names the assertion audience or an Entra agent blueprint. It keeps each token in memory, so once such a server exists, this key signs on a live call only when a new token is needed.

Like the two Ed25519 seeds, its private half is sealed under the sealing key before the row reaches the database. The sealed value names its purpose and key id, so a copy of the database yields nothing without `secret.key` and a sealed key cannot be moved to another row. The server publishes the public halves at `/.well-known/straza/client-assertion-jwks.json`, a plain RFC 7517 key set that the identity provider stores as the JWKS URL of each agent's client. It builds that set from the opened private keys, never from a column a database write could change.

Each client assertion key also has a self-signed X.509 certificate, which an Entra agent blueprint holds so that Entra accepts the key's assertions. The server builds it from the key and stores it nowhere. Its subject names the key id, it is valid for 730 days from the key's creation, its serial comes from the key id, and it is signed with SHA-256 and RSA PKCS#1 v1.5. Those signatures are deterministic, so every replica builds the same bytes and presents the same thumbprint. `strazactl signing-keys certificate client_assertion <kid>` prints it, and `strazactl signing-keys list` shows when each certificate expires. In the console, Settings, **Agent signing keys** downloads it and shows the same date. A key whose certificate has expired signs no Entra assertion, and the refusal names the rotation. When a provider names an Entra blueprint or `identity.entra` is set, the Overview warns a full administrator 30 days before the active key's certificate expires, and again once it has. Because the certificate is self-signed, a tenant policy that limits certificate lifetime below 730 days or requires a trusted certificate authority refuses its upload.

On a provider that names an Entra agent blueprint, the key signs the blueprint's certificate assertion each time an agent needs a new token. Entra answers the blueprint with an exchange token for the agent's identity, which Straza sends once, to get the agent's own token, and never keeps, logs or returns. The agent's token stays in memory until shortly before it expires, about an hour, as [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md#entra-agent-identity" >}}) explains. Whoever holds the key can get a token as every agent identity of every blueprint that holds its certificate, so give Straza a blueprint of its own. Upload the certificate only there and, when `identity.entra` is set, to the Straza service app in Entra.

A client assertion key never promotes itself, unlike the session key. Entra matches an assertion to a certificate the blueprint holds, so a key that started signing before its certificate reached the blueprint would refuse every Entra agent. A rotation therefore has three steps:

1. `strazactl signing-keys rotate client_assertion` stages a new key. Every replica publishes it within 30 seconds, and it signs nothing yet.
2. If an Entra agent blueprint uses the key, an Agent ID Administrator uploads the new key's certificate there. If `identity.entra` is set, upload the certificate to the Straza service app in Entra too, under **Certificates & secrets**, because the key signs strazad in to Microsoft Graph. Entra holds several certificates at once, so the old key keeps working meanwhile.
3. `strazactl signing-keys promote client_assertion <kid>` makes it the signing key. The replica that takes the call signs with it at once, and every other replica does within 30 seconds. The previous key stays published one more minute, which covers every assertion it signed.

In the console, Settings, **Agent signing keys** runs the same three steps. **Rotate key** stages the key, the rotation panel downloads its certificate and shows the SHA-1 thumbprint Entra lists it under, and **Promote** stays off until the minute has passed and asks you to confirm the upload. The certificate and the upload show only when a provider names an Entra blueprint. The Overview names a key that has been staged for over a day without a promote.

Promote refuses a key staged less than a minute ago, so every replica publishes the key before anything signs with it. A Keycloak or Okta lane skips step 2 when no Entra blueprint uses the key and `identity.entra` is not set. It still runs step 3, one command more than before. When a key is staged and none is active, the refusal of an agent's call names the promote command. The database allows one staged and one active key of this purpose, so two replicas that act at the same moment still create one key and promote it once. `strazactl signing-keys retire <kid>` takes one key out of the key document on every replica within 30 seconds when a key may have been copied. An Entra blueprint, and the Straza service app in Entra when `identity.entra` is set, still accept that key until its certificate is removed there, so remove it from each at once. Creating, rotating, promoting, retiring and printing the certificate need a full administrator, the role `straza-admin` or an admin API token with the scope `full`, and a session that a coding harness checked in is refused even then. The promotion's `straza.audit.admin` record names the administrator who made it.

When you upgrade from a version older than the one that brought promote, run every replica on the new version before the next rotation of the client assertion key. An older replica still promotes a staged key by itself after a minute. Use the strazactl of the same version too, because an older one has no promote command and says that a new key starts signing by itself.


The sealing key is 32 random bytes in `secret.key` under the data directory, or wherever `secrets.kekFile` points, created on the first boot when absent. Server messages call it the KEK, the key-encryption key. It seals every stored MCP server secret, every OAuth grant and server token a person stores, and the private half of all three signing keys with NaCl secretbox before the row reaches the database. The server opens a credential only at the moment a call needs it. It opens the signing keys when it starts, and it refuses to start on one it cannot open. The database therefore holds these keys and credentials only as ciphertext, and the file holds the only key that opens them. Values written into a server's manifest are not among them, as [What a copy yields](#what-a-copy-yields) explains.

## Keys the server owns


| Kind | Lives in | Lives for | Rotate or revoke | A copy yields |
|---|---|---|---|---|
| Session signing key | the `signing_keys` table, the seed sealed under the sealing key | until rotated, through staged, active, retiring and retired | `strazactl signing-keys rotate session` | every token kind for any user |
| Client assertion key | the `signing_keys` table, purpose `client_assertion`, the private half sealed under the sealing key | until rotated, through staged, active, retiring and retired, with a certificate valid for 730 days from its creation | `strazactl signing-keys rotate client_assertion`, then `strazactl signing-keys promote client_assertion <kid>`, and `strazactl signing-keys retire <kid>` for a key that may have been copied | nothing without the sealing key, and with it a token as any agent whose client trusts the key document or whose Entra blueprint holds its certificate, and, when `identity.entra` is set, as the Straza service app in Entra, which can add any account of your tenant to any role group |
| Snapshot signing key | the same table, purpose `snapshot`, the seed sealed under the sealing key | until replaced | no rotation withdraws it today, as described below | a policy every workstation accepts |
| Sealing key | `secret.key` in the data directory, 0600 | until replaced | a procedure, described below, that moves the signing keys and re-enters every stored secret | all three signing keys and every stored secret, together with the database |
| Approver TLS pair | `approver-tls/` in the data directory, P-256, self-signed | 820 days, with a boot warning 30 days ahead | delete the directory and restart, revoke the old phones, then every phone enrolls again | the approver listener's identity to every pinned phone |
| WebPush signing key | `approval.push.webpush.vapidKeyFile`, P-256, minted once | no expiry | replacing it ends every browser push subscription | pushes to those subscriptions, which carry no content |
| Main TLS pair | `server.tls.certFile` and `server.tls.keyFile`, yours | your own PKI's term | replace the files and restart, there is no hot reload | the server's identity on the wire |
| Proof nonce key | the settings table, row `authn.dpopNonceKey`, created at the first start and shared by every replica | until replaced | no rotation command exists, and replacing it voids the mark of every upload address that was handed out before | nonces strazad accepts, which are worth nothing without a machine's key, and marks for [upload addresses]({{< relref "guides/serve-mcp-apps/send-a-file.md#send-a-file-to-an-address-the-api-hands-out" >}}). With such a mark, a text that fools an agent can send the agent's file to a stranger's address on a host that a server's document names |

## Tokens Straza mints


The session token, the approver device token, the login token, the connect state and the git grant are JWTs signed under the session signing key, and each dies at its own expiry. Of those, the approver device token and the connect state also carry a `use` claim that opens exactly one door. The login codes, the authorization codes of the browser sign-in, the phone enroll token and the decision challenge are random values that the server checks and burns. A caller's own token for a server is that server's secret, sealed. The admin API token is the one long-lived bearer secret: 32 random bytes shown once and stored as a SHA-256 hash, so a copy of the database yields no usable token. It is also the only credential strazactl runs on.


A session token from a key enrollment also carries the thumbprint of the machine's key as `cnf.jkt`, and strazad accepts it only with a fresh DPoP proof (RFC 9449) from that key. Every session that `straza service` starts carries one, an AI agent's session included, as [Credentials and sessions]({{< relref "security/credentials-and-sessions.md#enrollment-bound-to-a-key" >}}) explains.

| Kind | Lives in | Lives for | Rotate or revoke | A copy yields |
|---|---|---|---|---|
| Session token | the memory of `straza service` on the workstation and its `sessions.json` file, which only the service's own account and administrators can read, and gateway memory | 300 seconds, refreshed, inside a session that ends after 12 hours | `strazactl sessions revoke`, or disabling the user | nothing without a fresh proof from the machine's key, for a token of `straza service` |
| Approver device token | the phone, or the enrolled browser | 7 days, renewed by a signature from the phone's key or by a signed decision | `strazactl approvers revoke` | until the device first uses the token that replaced it, a changed or removed push route and removing the device. A phone's token also opens the pending list, the history and the person's waiting devices, and can report an older app build, after which the next device may need no confirmation. A browser's token shows no request without a signed-in session of its person. Never a decision and never a renewal |
| Login token of the built-in issuer | the workstation, briefly | 10 minutes | expires | for its 10 minutes, enrollment and every admin and self-service route open to that user, a new approval device included |
| Connect state | the browser, during an OAuth connect | 10 minutes | expires | starting a sign-in as that user, and nothing more: strazad redeems a provider code only when the state names the user of the session that presents it, so a stolen state needs its owner's session too |
| A caller's own token for a server | the `credentials` table, sealed under the sealing key, one row per person and server | the date the person recorded, or until removed | Remove under MCP servers on the self-service page, `straza disconnect <server>`, a deactivation by your identity manager or Entra, or deleting the user. Disabling the person in Straza keeps it | that person's identity at the server, together with the sealing key |
| Login codes of the device flow | server memory | 10 minutes, single use | expires | redeeming a pending login into a login token |
| Authorization codes of the browser sign-in | server memory, and for a moment the redirect to the person's machine | 60 seconds, single use, bound to the client, the redirect, the PKCE challenge, the nonce and the user | expires or burns on the first redemption | nothing without the PKCE verifier, which only the waiting `straza service` or console tab holds |
| Phone enroll token | shown once as a QR, stored as a hash | 10 minutes, single use | expires or burns on use | enrolling a foreign phone as that user's approver device, which waits to be allowed when the user has a phone that can confirm it |
| Decision challenge | the `approver_challenges` table | 5 minutes, single use | expires | nothing without the phone's key |
| Admin API token | the settings table, as a hash, with its scope, and wherever a person puts the value, such as `STRAZA_API_TOKEN` for strazactl | as long as it was minted for, or forever when no expiry was given | Revoke under Settings, API tokens in the console, or `strazactl api-token revoke` | everything in its scope, from any machine, until it expires or is revoked |


strazactl keeps no login. It runs only on an admin API token in `STRAZA_API_TOKEN`, so no admin credential sits on a machine unless someone puts a token there. strazad refuses the login that older versions of strazactl kept in `~/.straza/credentials.json`, so a file left from one works nowhere and can be deleted. An AI agent runs as its person and can read whatever the person leaves in its reach, so never put a token where an agent runs as you. On Linux the person's Straza key and sessions are out of its reach, because `straza service` keeps them under its own OS account. [The security model]({{< relref "security/security-model.md#an-agent-that-holds-its-persons-sign-in-can-still-enroll-an-approval-device-in-some-cases" >}}) explains what that allows.


The scope on an admin API token is the whole story of what a copy yields. A token with `full` or `tokens:write` can mint itself a `full` token. A token with `identity:write` can assign `straza-admin` to any person and set the break-glass password, and one with `scim:write` writes the membership of every role, `straza-admin` included. Treat all four as root: give them to the operator, and the two `scim` scopes to the identity manager only. The identity manager's SCIM credential is the same token kind with the `scim` scopes, and [Hardening]({{< relref "security/hardening.md" >}}) walks its rotation.

## Keys other parties hold


| Kind | Lives in | Lives for | Rotate or revoke | A copy yields |
|---|---|---|---|---|
| Phone signing key | the enrolled device, P-256, public half in `approver_devices` | the enrollment | `strazactl approvers revoke`, then enroll again | decisions that phone may sign, each needing a live challenge |
| AI agent key | `key.pem` in the state directory of `straza service` on the agent's machine, Ed25519, public half in the settings table | no expiry | `straza keygen --force` and register again, or `strazactl users nhi-key unset` | logins as that identity for as long as the public half stays registered |
| Machine key of a key enrollment | `key.pem` in the state directory of `straza service` on the enrolled machine, Ed25519, public half and thumbprint on the device row | until the sign-in deadline, `governance.signInMaxAge`, 7 days by default from the sign-in of the key enrollment | `strazactl devices revoke`, disabling the user, or a new key enrollment of the same machine, which replaces the key | check-ins as that person until the deadline. A copy and the machine both raise the one stored counter, so the first check-in that sends a counter at or below the last one accepted revokes the device |
| Pinned snapshot keys | the enrollment record of `straza service` on every workstation, or the administrator-owned `config.yaml` of a managed install, in `/etc/straza` or on Windows in `C:\ProgramData\straza`, public halves only | until the workstation enrolls again | `straza enroll`, which pins the server's whole published set again, or on a managed install `straza install --managed --server <strazad URL> <harness>` run again by an administrator | nothing to sign with, though write access to the record or the managed file redirects the workstation's trust |

A phone decides only by signing a fresh single-use challenge, and it renews its 7 day token the same way, so a copied approver token can neither decide nor renew. A signed decision that asks for one also returns a fresh token when strazad can record it. Each renewal and each fresh token ends the token it replaced once the device has used the new one. The server keeps only the public half of the key. It stores the key posture the device reports without checking it, so the key proves which enrolled device decided, and not that a person did.

## Passwords


| Kind | Lives in | Lives for | Rotate or revoke | A copy yields |
|---|---|---|---|---|
| Local user password, a person's only, because an AI agent or a service account signs in with its key and strazad refuses it a password | the `users` table as a bcrypt hash | no expiry | `strazactl users set-password` | a login as that user in the standalone profile |
| Bootstrap admin password | printed once at the first boot of an empty standalone store, as the `password` field of a warning line in the server log, which keeps it in every copy of that log until the password is changed | until changed | `strazactl users set-password admin` | full administration |
| Break-glass password | for an account no identity manager can disable. Standalone prints it once as the `password` field of a warning line in the first boot's server log, which keeps it in every copy of that log until the password is changed. Enterprise creates the account with no password and logs none. The first admin sets one, or `strazad break-glass set-password` on the server host prints a new one once on the terminal | until changed | `strazactl users set-password break-glass` on an admin API token, or `strazad break-glass set-password` on the server host of an enterprise server | full administration in both profiles, through the emergency sign-in in the enterprise profile |

In the enterprise profile people have no local passwords, because the identity provider owns the login and its second factor. The break-glass admin is the one exception. strazad keeps its own sign-in page mounted as the emergency sign-in, and that page accepts the break-glass account and nobody else, so a hash that `strazactl users set-password` stores on any other user opens nothing. The page refuses the account too while it has no password, and every boot until then logs the warning `BREAK-GLASS: the emergency sign-in is closed` with both ways to set one.

The console offers Emergency sign-in under its sign-in button, which is the break-glass admin's one way in. Every interactive login as break-glass lands on the audit chain as an alarm, in both profiles. Nobody logs in as it unnoticed.


The identity provider can never become the emergency admin. An account named `break-glass` at the identity provider is refused on every sign-in route with "the account break-glass at your identity provider cannot sign in to Straza, because break-glass is the local emergency admin and signs in with its own password only. Rename or remove that account at the identity provider." Each attempt writes a login failure with the reason `external identity names the break-glass account` and a warning in the server log, and it never links the two accounts. If a server finds its break-glass row linked to an external identity by an earlier version, it keeps the link as evidence, refuses it, and warns at every start with the external id and the two steps to take: read the audit chain for actions by break-glass, and rotate its password.

### Recover from a lockout with the break-glass admin


The drill is the same in both profiles. It works while the identity provider is down, because strazad starts and runs without it, so leave `oidc.issuer` in the settings. strazad does not start when the provider answers under another issuer than `oidc.issuer`. Its last line on standard error then names both, so correct the setting and start it again.

1. Open the console and choose Emergency sign-in under the sign-in button. On a server without an identity provider the card shows no Emergency sign-in, because Sign in already opens the same page, so press Sign in. The tab goes to the server's own sign-in page and comes back to the console after it.
2. On that page enter the username `break-glass` and the vaulted password, and the code when the page asks for one. The console signs you in with full administration.
3. Fix what locked you out: assign `straza-admin` back to a person, or repair the identity provider settings, then sign in as yourself again.
4. Rotate the break-glass password from a terminal, because the console has no password control. While still signed in, open Settings, then API tokens, and mint a token with the scopes `identity:read` and `identity:write` and the shortest lifetime. Run strazactl on it in a terminal where no agent runs as you. `read -rs` reads the pasted token without showing it and keeps it out of the shell history.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
export STRAZA_SERVER=https://straza.example.com
read -rs STRAZA_API_TOKEN && export STRAZA_API_TOKEN
strazactl users set-password break-glass --password '<new password>'
```
{{< /command >}}

The rotation needs both scopes, because strazactl looks the account up before it sets the password. Then revoke that token under Settings, API tokens, and every break-glass session under Sessions.

The login leaves three traces:

- On the audit chain, a `straza.audit.authn` login event names the user break-glass.
- Every default sink receives a `straza.identity.updated` event with the action `breakglass.login` on the event stream.
- The server log gets the line `BREAK-GLASS LOGIN`. Alert on that line.

A wrong password leaves a login failure with `via` `password`. In the enterprise profile every other username on that page leaves one without a user, because the page refuses it before judging any credential. The submit is throttled per client address, two a second by default.


If the vaulted password is lost as well, the last resort on an enterprise server is `strazad break-glass set-password` on the server host. Give it the same `--config`, `--profile`, `--data-dir` and `--store-dsn` that `strazad serve` runs with. It prints a new password once on your terminal, never into the server log, and the next emergency sign-in reads it with no restart. It changes nothing on a database whose schema belongs to another release, or one that strazad serve has never booted on, and says what to run first.

{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
strazad break-glass set-password --config straza.yaml
```
{{< /command >}}

A standalone server has no such command. Its last resort is to write a new bcrypt hash into the `password_hash` column of the break-glass row in the `users` table. The next emergency sign-in reads it, and no restart is needed. `htpasswd -nbBC 10 x '<new password>'` prints such a hash after the colon.

```sql
UPDATE users SET password_hash = '$2y$10$...' WHERE username = 'break-glass';
```


The command leaves one `user.update` record on the audit chain, with no actor and the reason `set on the server host with strazad break-glass set-password`. The database edit leaves none. Note that edit in your own incident record, and never delete the data directory of a real deployment to get back in.

A role assignment inserted by hand is a different matter and not a recovery path. The running server keeps the roles it resolved for at most 300 seconds, so the row takes effect within 5 minutes with no restart. It carries no origin and no actor, and the identity manager's next reconciliation removes it. Sign in as break-glass and assign the role through the console or the CLI instead. When an identity manager writes role membership over SCIM, restore the membership there as well, or its next full membership write removes the console assignment too.

A first boot that stops after it creates the break-glass account and before it assigns straza-admin leaves the account without the role, and on standalone with a password nobody saw. The next boot assigns the role again. It also replaces a straza-admin assignment of the account whose validity window has ended or not begun, logs `the break-glass admin held no straza-admin assignment in force` and announces the change to your identity manager.

That boot never sets a password. If nobody holds one, have an admin set it with `strazactl users set-password break-glass --password '<new password>'`. When no other admin exists, set `oidc.bootstrapAdmin` to your username and restart strazad. Sign in through your identity provider to become an admin, and then set the break-glass password, or use the last resort above.

## Secrets you bring


These are issued by another system and rotated there. Straza reads them from its config file, a sibling file, or the environment, and never returns one to a client.

| Kind | Lives in | Rotate or revoke | A copy yields |
|---|---|---|---|
| OAuth provider client secret | `oauth.providers.<name>.clientSecret` or its file | at the provider, then edit the config and restart | redeeming and refreshing grants for that app registration |
| An AI agent's identity provider client secret | a root-owned file that systemd passes to `straza service`, or in a container a file mounted only into the service's container, named for the agent's user id and never read from the agent's environment | at the identity provider, then replace the file | logins as that AI agent |
| APNs key and FCM key file | `approval.push.apns.keyFile` and `approval.push.fcm.serviceAccountFile` | in the Apple and Google consoles | sending pushes to the Straza approver app |
| Slack bot token and signing secret | `approval.channels.slack.botToken` and `signingSecret`, or their files | in the Slack app settings | the signing secret forges approval decisions arriving from Slack |
| Sink signing secret | `sinks[].secret` or `secretFile` | edit the config and restart | forging audit deliveries into your SIEM |
| Object store keys | `capture.bodyStore.accessKey` and `secretKey`, or their files | at the object store | recorded conversation bodies |
| Metrics token | `server.metricsToken` | edit the config and restart | content-free metrics |
| Push relay token | `approval.push.relay.tokenFile`, minted by strazad on first use | delete the file and restart strazad, which mints a fresh one | content-free push envelopes through the relay |

## What a copy yields


A copy of the database holds the three signing keys and the stored credentials only as ciphertext under the sealing key, and admin API tokens and passwords only as hashes. By itself it mints no token, signs no policy and yields no credential.

It does yield every value written into a server's manifest, because the manifest is stored as plain JSON in the `apps` table. A credential typed into a fixed environment variable, an argument or an address sits there in clear. The server's lists and exports show secret-shaped values masked while storage stays plain text, so keep a credential in the server's secret, set with `strazactl apps secret set`, and never in the manifest.

A copy of the sealing key yields nothing on its own. Together with the database it yields every sealed credential and all three signing keys, so it mints every token for any user and signs a policy every enrolled workstation accepts. The session key has a rotate command for that case, and the snapshot key has no rotation that withdraws it, as the next section says. A copy of the approver TLS pair lets an attacker stand in for the approver listener to every phone that pinned it. The data directory of a standalone deployment holds the store, the sealing key and the approver pair at once, so a copy of that directory is a copy of the deployment.

## Back up and rotate by procedure


The backup is the store plus three files, the sealing key, the approver TLS pair and the WebPush key, and [Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md" >}}) says what breaks without each. Keep the copy of the sealing key somewhere other than the database backups, because a backup that holds both is a copy of every key. Neither the snapshot signing key nor the sealing key has a rotate command. Replacing the sealing key is the procedure below, in which one command moves the signing keys to the new key and every sealed credential is entered again. No procedure withdraws an old snapshot key today.


The server publishes every snapshot signing key it has stored, whatever its status, and `straza enroll` pins the whole published set. On a managed install, `straza enroll` keeps the set that `straza install --managed` pinned. To pin the published set again there, run that install again. Setting the active row to `retired` by hand makes the server generate a new key at its next start, and it withdraws nothing. A workstation whose keys have not been pinned again refuses every snapshot the new key signs, from the next policy publish on. It decides with the policy it holds until the session time at the first refusal and the offline grace have run out, and then denies every governed call. For a new session, at most the grace counts. A workstation pinned again holds the old key beside the new one, so it still accepts a policy signed with a copy of the old key. A suspected copy of the database together with the sealing key therefore cannot be answered by rotating this key, which is why the sealing key and its copies stay apart from the database and its backups.


To replace the sealing key, run these steps in this order. A row sealed under the old key cannot be opened under the new one, and the server refuses to start while it holds a signing key it cannot open, so the signing keys move to the new key first.

1. Stop every replica of the server.
2. Write 32 new random bytes to a second file, for example with `head -c 32 /dev/urandom > secret.key.new`, and set its mode to 0600.
3. Run `strazad reseal-signing-keys --new-kek-file secret.key.new` with the same `--config`, `--profile`, `--data-dir` and `--store-dsn` that `strazad serve` runs with. It opens each signing key with the old key, seals it with the new one in a single write, and prints how many it moved. On Kubernetes the command runs in a one-off pod, as [Replace the key-encryption key]({{< relref "guides/operate/kubernetes-with-helm.md#replace-the-key-encryption-key" >}}) shows.
4. Put the new file in place of `secret.key`, and give every replica the same file.
5. Start the server. The signing keys are the same keys, so sessions, enrolled workstations and agents that sign in with client credentials carry on. A server whose secret was sealed under the old key now reads `requires a credential and none is stored` and fails closed.
6. Set every server secret again with `strazactl apps secret set`, each `--role` override and each `--listing` credential included.
7. Have every person connect their OAuth apps and enter their own server tokens again. Until they do, those servers fail closed for them.

If the old key may have been copied together with the database, that copy opens the signing keys as well as the secrets. Run `strazactl signing-keys rotate session`, rotate the client assertion key, and change each of those secrets at its source, because a copy of the database taken before the swap still opens under the old key.


The approver TLS pair rotates by deleting `approver-tls/` and restarting, after which every phone enrolls again because its pin changed. List the devices with `strazactl approvers list` and revoke each person's old phone with `strazactl approvers revoke` and its id before the person pairs again. Without the revoke the new pairing waits, because a phone with build 39 or later of the Straza approver app still counts as the one that allows its person's new devices, although it can no longer answer. [Replace the approver certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}) has the steps.

The WebPush key is best never rotated at all, since every browser subscription is bound to it. [Credentials and sessions]({{< relref "security/credentials-and-sessions.md" >}}) follows one workstation's tokens through their life, and [Hardening]({{< relref "security/hardening.md" >}}) shows the rotation of the session signing key step by step.
