---
title: Lifetimes and timeouts
description: How long each token, credential, session, approval and record lasts, the setting that changes it, and what happens when it runs out.
pagetype: reference
weight: 6
draft: false
keywords: lifetime timeout ttl expiry session token sign-in deadline device credential offline grace push stream hold ticket retention janitor git grant
---



Each row says how long one thing lasts and what happens when it runs out. The small line under a row's name is the setting that changes it, and a row without one is fixed. A dotted key such as `governance.deviceTokenTTL` lives in the strazad configuration file, and the [configuration reference]({{< relref "reference/configuration.md" >}}) gives its environment variable where it has one. A key that starts with `approve.` belongs on a policy rule, as the [PolicySet grammar]({{< relref "reference/policyset-grammar.md#approve" >}}) shows.

## Sign-in and enrollment


| What | Default | When it runs out |
|---|---|---|
| A browser sign-in of `straza enroll` | 5 minutes | The command stops with "The browser sign-in did not finish within 5 minutes." and closes the port it waited on. Run it again and sign in on the page it opens. |
| The authorization code of a browser sign-in on Straza's own page | 60 seconds, used once | The program that asked for it redeems it as soon as the browser returns. strazad refuses a late or repeated code, and the sign-in starts again. Under the enterprise profile your identity provider sets this time. |
| How old a browser sign-in may be when it enrolls a person's machine | 10 minutes, and up to 1 minute ahead of strazad's clock | strazad refuses the enrollment with "more than 10 minutes ago", or with "ahead of the Straza server's clock". Run `straza enroll` again. |
| The one-time code of a sign-in with `--use-device-code` on Straza's own page | 10 minutes. `straza enroll` asks every 2 seconds, and waits 5 seconds longer after each `slow_down` answer. | `straza enroll` stops with "the sign-in code expired before it was approved". Run it again and approve the new code. Under the enterprise profile your identity provider sets this time. |
| The ID token from Straza's own sign-in, for a person or for an AI agent's key | 10 minutes | A person's token is used once, to enroll, and is not kept. `straza service`, the Straza background service, keeps an AI agent's token until 30 seconds before it expires and checks the agent in with it at each session start. Under the enterprise profile your identity provider sets this time for a person's token. |
| The sign-in deadline of a key enrollment <span class="knob">governance.signInMaxAge</span> | 7 days, `168h`, in both profiles | strazad refuses the next key check-in and the next refresh of a key-bound session with "Your last sign-in on this machine was more than 7 days ago", naming the configured period. A session therefore ends within one token lifetime, 300 seconds, of the deadline, even inside its 12 hours. The person signs in again with `straza enroll`. Every person's machine that `straza service` enrolls has this deadline. It counts from the identity provider sign-in that the key enrollment used, the ID token's `auth_time`, or from the enrollment when the token carries no sign-in time. Use never renews it. Your identity provider's session policy decides whether that sign-in makes the person authenticate again, so when you lower this setting for an AAL2 policy, set its reauthentication period to match. |
| A bearer device credential <span class="knob">governance.deviceTokenTTL</span> | 30 days, `720h` | No client holds one. strazad refuses strazactl's sign-in and every bearer device credential, and the straza client enrolls with a key. A value above 30 days keeps the previous session signing key verifying that long after a rotation. |
| The signed assertion an AI agent sends with its own key | At most 5 minutes, used once | `straza service` signs a fresh one each time it needs a new ID token for the agent. strazad refuses one that lives longer or comes a second time. |
| Admin API token | The lifetime you pick when you mint it. The console offers 1 day, 7 days, 30 days, 90 days (the default), 1 year and never. `strazactl api-token create` takes any duration with `--ttl`, and without the flag the token never expires. | Every request with it is refused. Mint a new token in the console. |

## Sessions and the client


| What | Default | When it runs out |
|---|---|---|
| Session token | 300 seconds | `straza service` renews it when a call of its window arrives with 120 seconds or less left. The console renews its own once 60 seconds are left. A session that no call uses lapses at its expiry, and the window's next call checks in again with the machine's key. `straza service` keeps a window for seven days past its expiry, and drops the oldest unused one sooner when its user holds 256. After that, only a session start in the window checks in again. A window that the kill switch revoked stays refused while it is kept, unless the harness starts a session in it again. Every verifier accepts a token for 30 seconds past its expiry, to allow for clock skew. |
| An idle session | 600 seconds with no check-in or renewal | The session janitor, which runs once a minute, closes it and writes an audit record of the session's end with the outcome `idle-closed`. The window's next call checks in again. |
| Session lifetime <span class="knob">governance.sessionMaxLifetime</span> | 12 hours | The janitor closes the session even while it renews, and the audit record of its end has the outcome `lifetime-closed`. `straza service` starts a new session with the machine's key, and the person does nothing. The console and the self-service page sign you out. |
| Offline grace <span class="knob">governance.offlineGraceTTL</span> | 15 minutes under standalone, none under enterprise | A client that cannot reach strazad keeps deciding from its last signed policy for this long after its session token expired. Then it denies every governed call with `session token expired` and `the offline grace period` in the reason. [The comparison]({{< relref "reference/standalone-and-enterprise.md#offline" >}}) shows both profiles. |
| A revoke reaching a session whose push stream is down | A disable or lock of the user, or a revoke of the device, arrives with the next audit upload. An upload follows every recorded call within seconds while strazad can be reached. A revoke of one session, and every revoke when no upload gets through, arrives at the first call that renews the session, once 120 seconds or less of its token remain. For a session that keeps working, that is at most about 180 seconds after the token was minted | strazad refuses the upload, and `straza service` at once renews the session of that upload, and then the user's next live session. The refused renewal marks the session revoked with the server's sentence, and the next call is denied. A stream that reconnects and is refused renews at once. A session that makes no call decides nothing meanwhile. Under standalone, the offline grace adds its time while strazad cannot be reached at all. While `straza service` holds the session's push stream, the revoke arrives at once by push. |
| The nonce in a DPoP proof | A new nonce every 60 seconds, and strazad accepts the current and the previous one | strazad answers 401 with a fresh nonce in the `DPoP-Nonce` header and writes no audit record. `straza service` then signs the request again once. Every request the service sends carries a proof, and strazad refuses a repeated proof id for 3 minutes. Every replica refuses it for a key enrollment or check-in, and only the same replica for a request with a session token. |
| The push stream `straza service` holds for a session | Open while the session's token is live | When it drops, the service reopens it after a random wait of up to 10 seconds, so the machines of a large install do not all come back in the same second. The wait grows up to 30 seconds while the stream keeps failing. The service also reopens a stream when nothing arrived on it for 60 seconds. Over HTTP/2 the stream shares one connection with the other requests to strazad. The service pings strazad when nothing arrived on that connection for 30 seconds, and opens a new one when no answer comes within 15 seconds. A session whose token lapses closes its stream, and the next renewal reopens it. |
| A new policy reaching a live session <span class="knob">snapshotLagSeconds in the managed config.yaml</span> | At once by the policy push on the session's stream. Without the push, a session that keeps working picks it up within about one call plus `snapshotLagSeconds`, 30 seconds by default. An idle session picks it up at its first call back when 120 seconds or less of its token remain, because that call renews the session, and otherwise from the call after it | After a decision, `straza service` asks the server for a newer snapshot at most once every `snapshotLagSeconds`. It fetches the snapshot that the push, that check or the renewal names, and verifies it before the session uses it. A session that keeps working renews about 3 minutes after its last token was minted. After a failed fetch, the service waits 30 seconds before trying again for that session, or `snapshotLagSeconds` when the managed config sets it. |
| A role assigned to a user or removed, reaching a live session | At once by the role push on the session's stream. The push is sent once and never repeated. A session whose stream is down or missed it follows at the first call that renews it, at most about 180 seconds after the change while it keeps working | `straza service` renews the session, and the hooks decide with the roles the user holds now. The window is not interrupted. A `straza` client older than this push ignores it and follows at its renewal. |
| A change to what a role contains, such as a role it implies, reaching a live session | At once by the role broadcast on every session's stream. It is sent once, so a session whose stream is down follows at the first call that renews it, at most about 180 seconds after the change while it keeps working | Every connected session renews once, whether or not its user holds the role, and the hooks decide with what the role contains now. A `straza` client older than the role push ignores it and follows at its renewal. |
| The service's question to strazad, for a server-checked rule or an approval on a local tool | 2 seconds. After a 401, the service renews the session once, in at most 3 seconds, and asks again for 2 seconds. After a 429, which means strazad is busy, it waits at most 2 seconds and asks again, up to twice | The call is denied. For a server-checked rule the reason starts "Straza: security layer unreachable for a server-checked action". |

## Approvals


| What | Default | When it runs out |
|---|---|---|
| Decision window of a hold <span class="knob">approve.timeoutSeconds</span> | 90 seconds. A rule may set 1 to 3600. | The request expires and counts as a deny. A held MCP call answers "Straza: approval request expired after 90s with no decision", followed by the request's reference. |
| How long a held MCP call keeps its connection open <span class="knob">approval.gatewayHoldSeconds</span> | 120 seconds, never longer than the decision window | The call answers that the approval is pending, with the seconds left in the window. The agent waits with the `straza__approval_await` tool or sends the call again. |
| How long a hold's approval stays usable <span class="knob">approve.retryTTLSeconds</span> | 60 seconds after the decision. A rule may set 1 to 600. | One identical call by the same person in the same session runs on the approval. After that, the same call asks for a new approval. |
| Decision window of a ticket <span class="knob">approve.ticketTTLSeconds</span> | 24 hours. A rule may set up to 30 days. | The ticket expires and counts as a deny. The next identical call opens a new ticket. |
| A ticket's grant <span class="knob">approve.grantTTLSeconds</span> | 1 hour after the approval. A rule may set up to 24 hours. | One later call that matches the approved one, from any session of the requester, runs on the grant. After that, the call opens a new ticket. |
| A ticket's reminder <span class="knob">approval.push.ticketReminderBefore</span> | 2 hours before the ticket expires | Straza sends one reminder when a channel that sends reminders is configured. A ticket whose whole window is shorter gets none. |
| The expiry check of pending requests | Every 15 seconds | A request past its window is marked expired within 15 seconds. |
| One wait of the `straza__approval_await` tool <span class="knob">max_wait_seconds in the tool call</span> | 30 seconds, at most 60 | The tool answers with the request's state and `timed_out` set to true. The agent calls it again. |
| The credential of a phone or browser that approves | 7 days. A signed decision can ask for a fresh credential, and strazad returns one when it can record it. A renewal or a fresh credential ends the old one once the device has used the new one. | The device renews it with a signature of its own key, even after it expired, while the device stays enrolled and its person stays active. |
| The enroll token for a phone or browser | 10 minutes, used once | The device cannot pair with it. The person mints a new one with **Add a phone** or **Use this browser** on their self-service page, or in the console for an admin's own phone. |
| A new phone or browser that waits to be allowed on a phone of its person | 15 minutes after it paired | strazad removes it, and the person pairs it again with a new enroll token. A person has one place for a new device. A denied or cancelled one holds it until the same time, unless an admin revokes it first. [Allow a new device]({{< relref "guides/approve/phone.md#allow-a-new-device" >}}) says who has to wait. |
| A signed decision from a phone or browser | The challenge lasts 5 minutes, and the device clock must be within 5 minutes of strazad | The decision is refused. |
| A button press in Slack | Its signed time must be within 5 minutes of strazad | The press is refused, so a replayed request does nothing. |
| Approval records <span class="knob">approval.retention</span> | 30 days | The janitor, which runs once an hour, deletes decided and expired records older than this. |

## Git grants {#git}


| What | Default | When it runs out |
|---|---|---|
| A git grant | 120 seconds from its issue | `straza service` holds it in memory for the git command that asked for it, never gives it to git, and drops it at its expiry. A fetch grant opens every request of one fetch, and a push grant that names updates is used up by the push. A resource server refuses a grant that claims a lifetime over 300 seconds, and one that arrives 60 seconds or more after its expiry. The next git command asks for a new grant. |
| The wait while an approval on a git grant is open <span class="knob">approve.timeoutSeconds</span> | The rule's decision window, 90 seconds by default | git waits the whole window, with a wait line at once and then every 5 seconds. When the window ends with no decision, git stops with "Straza: approval request expired after 90s with no decision", followed by the request's reference. A ticket rule keeps no git command waiting: the command stops at once, and runs on the approval when the person runs it again. |
| One request for a git grant while an approval is open <span class="knob">approval.gatewayHoldSeconds</span> | strazad answers the first request without waiting, and holds each later one for at most 5 seconds, never longer than this setting | `straza service` asks again at once, then at most once every 5 seconds, until the approval is decided or its window ends. |
| A git command's question whether Straza serves its repository | 30 seconds | git stops with "Straza: `straza service` did not answer in time, so this git command did not run. Run `straza doctor` to see why." |
| A git host that a server's git block adds or drops, reaching a machine | At the next session start or session renewal on that machine. A session that keeps working renews about 3 minutes after its last token was minted | `straza service` rewrites the machine's host file from the server's answer, so git hands that host to Straza or stops doing so. |

## Changes and drafts


| What | Default | When it runs out |
|---|---|---|
| A draft an AI agent submits | 14 days after its latest revision | The draft closes as expired, and the audit record carries the action `draft.expire`. A draft from the console, strazactl or the apps directory does not expire. |
| The check of a new draft revision | Every 30 seconds, and at once when an agent submits | A revision that nobody checked yet gets its check on the next pass. |
| The scan of the apps directory <span class="knob">apps.pollInterval</span> | Every second | A manifest added or changed in the directory becomes a draft for a person to publish. |

## MCP servers


| What | Default | When it runs out |
|---|---|---|
| One tool call to an MCP server <span class="knob">limits.timeoutSeconds in the manifest, else apps.upstreamTimeout</span> | 30 seconds | The call fails, and Straza does not send it again. The error says that the server did not answer in time, that the call may have taken effect, and to check before trying once more. For a tool on a REST API server whose document sets `access: read`, the error says instead that the tool only reads, so the agent can call it once more. The call's outcome record on the audit trail reads `timeout`. |
| A server's health check <span class="knob">apps.healthInterval</span> | Every 20 seconds | Each check also compares the server's tools with the last inventory. |
| The views a server links | Read again every 10 minutes | When the server stops answering, Straza drops its copy at most about 20 minutes after the last answer. |
| A person's sign-in at a server's OAuth provider, from Connect to the callback | 10 minutes | The callback is refused. Start connecting again. |
| A person's OAuth token for a server <span class="knob">oauth.refreshWindow, oauth.refreshInterval</span> | Refreshed once it expires within 10 minutes, checked every minute | The refresh worker renews it before it expires. |
| An agent's own token on `credential.agents: client_credentials` | As long as the provider says, about an hour from Entra. Straza keeps it in memory and renews it 60 seconds before it expires. One fetch gets 3 seconds, which cover both requests of the Entra exchange | When a fetch takes longer, the call is refused with an error that says the provider did not answer. After a refused fetch, the agent's next request to the provider waits 1 second, doubling up to 30 seconds. A disable in Entra reaches the agent at its next fetch. |
| An AI agent's token from your identity provider for a server | Renewed 60 seconds before it expires, and kept for 24 hours at most | Straza fetches a new token from the provider. |

## Audit and retention


| What | Default | When it runs out |
|---|---|---|
| Recorded conversation turns <span class="knob">governance.captureRetention</span> | 30 days | The janitor, which runs once an hour, deletes them. It also deletes their copies on the audit stream, in the outbox table and among the parked events of a sink. A stream copy's time counts from its arrival. A copy on the stream or in the outbox table stays longer while the audit log does not have its record yet. |
| A message on the audit stream <span class="knob">events.auditStreamMaxAge</span> | 60 days, or twice the conversation retention when that is longer | The stream drops it. A sink that stays down longer misses the records that aged out. If strazad was down for longer and a record aged out before the audit chain had it, it is sent again from the outbox table. A recorded prompt or reply leaves the stream after `governance.captureRetention`. |
| A published audit row in the outbox table <span class="knob">governance.outboxBulkRetention</span> | 48 hours, or the retention of recorded turns when that is shorter | The janitor deletes it once strazad has found its record in the audit log. strazad compares the two every five minutes, and a row it has not compared yet stays. |
| Delivery to a sink | Retries from 1 second, doubling up to 1 minute, for 4,320 attempts, about three days. A refusal that repeating cannot fix gets 3 attempts. | The event is parked in the sink's dead-letter lane. Replay it with `strazactl sinks replay` once the receiver is healthy. |
| The wait for room in a full audit queue <span class="knob">governance.auditBackpressure: block</span> | 25 seconds | The decision is refused with "Straza: this action did not run, because its audit record could not be written while Straza cannot reach its database." |
| The sentinel's deny count <span class="knob">governance.sentinel.denyBurstWindow</span> | Over 1 minute | An older deny no longer counts toward a burst. |
| The sentinel's memory of a denied shell command <span class="knob">governance.sentinel.variantWindow</span> | 10 minutes | A variant of the command no longer raises a verdict. |
| The sentinel's memory of a written file <span class="knob">governance.sentinel.writeExecWindow</span> | 30 minutes | Running the file no longer raises a verdict. |

## Keys and connections


| What | Default | When it runs out |
|---|---|---|
| The previous session signing key, after a rotation | The new key signs about 60 seconds after the rotation. The previous key then verifies for `governance.deviceTokenTTL` more, 30 days by default and never less | The previous key stops verifying once every credential it signed has expired. [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md" >}}) describes the rotation. |
| The previous client assertion key, after a promote | A staged key signs only once an administrator promotes it, at the earliest a minute after the rotation. The previous key leaves the key document about 90 seconds after the promote | Your identity provider no longer finds the previous key in the document. An Entra blueprint, and the Straza service app in Entra when `identity.entra` is set, accept it until its certificate is removed there. |
| An admin change | strazactl waits 30 seconds, and strazad stops a write after 5 minutes | strazactl says the change may still be running and how to check it. strazad answers that the change did not finish and may or may not have been applied. A session or device revoke that runs past the 5 minutes gets that same answer. It either took effect completely or changed nothing, so read the session or device back before you repeat it. |
| The push stream to a client | A heartbeat every 25 seconds | A proxy in front of strazad must keep an idle stream open for longer than this. |
| An idle keep-alive connection | 120 seconds | strazad closes it. The listener sets no write timeout, because held calls and event streams stay open. |
| Reading a request's header and body | 5 seconds for the header, 30 seconds for the header and the body together, and 4 minutes for the body of `/mcp`, `/mcp/{server}` and `/v1/audit/batch` once strazad has verified the session token | strazad stops reading and drops the request, so a client that stalls mid-body no longer holds the connection. An MCP request whose body came too slowly gets a JSON-RPC error that says Straza cut it off. The limit ends once the body is read, so held calls and event streams run on. It does not apply to the files that a call sends. |
| Reading the files that a call sends | No limit on the whole upload, and at least 1 MB in each minute | strazad stops the upload, the API does not get the whole request, and the agent reads that the upload was too slow. The tool's own time limit starts after the last byte. |
