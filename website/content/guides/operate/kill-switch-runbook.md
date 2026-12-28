---
title: Kill-switch runbook
description: Stop one identity or stand down every session, and confirm the stop landed.
summary: >-
  Three levers stop agents: revoke sessions to interrupt work and keep access, disable or lock a
  user to keep them out, or revoke one device to cut one machine. Each writes the audit chain
  and reaches every replica. An enrolled machine learns of it over its push stream, or else
  with its next audit upload or session renewal.
pagetype: how-to
weight: 80
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server in an Alpine 3.20 container on Linux, with mara's machine in a second container that ran two harness sessions through the Claude Code hook, and the push half then ran in the client's earlier daemon. On 2026-10-21 the session list, the disable, the hook deny and the service's log lines were captured again in an Alpine 3.20 container against a standalone server built from a working tree as v1.0.0-1570-gaf326165-dirty, where straza service, started with STRAZA_HOME, held the push stream. Every strazactl and curl block ran, the admin's strazactl on an admin API token minted in the console and the curl blocks on the token the page mints. The confirmation line of `strazactl devices revoke` was reworded after that run and is quoted from the code. The lock was checked with a refused session start, enroll and strazactl login, and strazactl no longer signs in, so that last check no longer applies. The path without push was checked with a hook that denied five minutes after its check-in. In headless Chromium the session revoke, disable, enable, lock, unlock and audit trail steps were clicked, and the device revoke and fleet stand-down were not. The identity manager route was not run
  except: the console's device revoke and fleet stand-down, and the route from the IGA
  date: 2026-10-06
applies_to: both
who: Admin, or a delegated admin who holds the identity, sessions and audit areas
where: Console or strazactl, and the agent's machine for the check
steps: true
modes: [console, cli]
mode_default: console
keywords: kill switch revoke deactivate incident disable lock push straza service
---


Stop one identity, one machine or every agent session during an incident, and confirm that the stop landed. Keep this page open while you work. Three levers differ in reach:

| You want to | Pull this lever |
|---|---|
| Interrupt what agents do now and keep their access | Revoke sessions. The console's Sessions page revokes many at once, and `strazactl sessions revoke` revokes one. |
| Keep an identity out until someone lets it back | Disable the user, or lock the user when your identity manager must not lift it. |
| Cut one machine and leave the person untouched | Revoke that device on the **Devices and keys** tab of the user's page, or with `strazactl devices revoke`. |


Every lever writes the audit chain and reaches every server replica over the event bus. An enrolled machine learns of it in under two seconds at the 99th percentile, the project's budget for the push path, while `straza service`, the Straza background service, holds the push stream of the session. Without that stream, a disabled or locked user and a revoked device reach the machine with the next audit upload, which follows every recorded call within seconds while strazad can be reached. A revoke of one session reaches it at the first call that renews the session, which is at most about three minutes after its token was minted for a session that keeps working. The same holds for every lever when no upload gets through. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#sessions-and-the-client" >}}) lists every lifetime a revoke waits on.


{{< diagram name="kill-switch" caption="A disable in your identity manager, the leaver route. A disable in the console or with strazactl starts the same cascade at the second box." >}}

## See what is running


The examples stop the person `mara`, enrolled on a machine that has started two harness sessions. Replace `mara` with the identity you are stopping, and list its live sessions first to compare afterwards.

{{< console >}}
{{< clicks "Sessions" "Active" >}}

Type `mara` in the search box.

{{< shot name="sessions-mara" caption="mara's two active sessions, grouped under her name." >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl sessions list --status active
```
{{< /command >}}

```table
ID                                    USER   HARNESS                                CLIENT                       ATTESTATION  WIRING      STATUS  LAST SEEN
01a15d8e-7298-782d-815b-356eaeecf7e3  mara   claude-code                            v1.0.0-1570-gaf326165-dirty  advisory     unmeasured  active  2026-10-21 08:22:58
01a15d8e-726c-757c-ad72-47783dd1d129  mara   claude-code                            v1.0.0-1570-gaf326165-dirty  advisory     unmeasured  active  2026-10-21 08:22:58
```

The listing is trimmed to her rows.
{{< /cli >}}

## Stop one identity


Disabling sets the identity's status to disabled, and the server cascades from there: it writes a revocation, revokes every active session, adds the identity to the in-memory denylist on every replica, pushes the revocation to the enrolled machines, and records one identity event on the audit chain. After a disable or a lock, approvals this person gave stop counting, so a call that was to run on one asks for a new approval.

{{< console >}}
{{< clicks "Users" "mara" "Stop access" "Disable" "Disable" >}}

{{< shot name="user-mara" caption="Disable sits in the Stop access menu at the top right of mara's page, under Lock." >}}

{{< shot name="user-disable" caption="The dialog says what a disable stops before you confirm it." >}}

{{< see >}}mara's page reads `disabled` beside her name. A strip under the head says `by an administrator` and carries **Enable**.{{< /see >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl users disable mara
```
{{< /command >}}

```text
disabled mara. Sessions revoked, lift with `strazactl users enable mara`
```
{{< /cli >}}


A disable from the console, strazactl or the admin API writes the status, the revocation record and the event that tells the other servers in one transaction. When the database refuses any of them, nothing changes, and the answer says so. When the write ends without a clear answer, Straza asks the database whether the disable was saved, and a saved disable answers and finishes as any disable does.

{{< fails >}}
`user USERNAME was not disabled: Straza could not write the change to its database, so nothing changed and the user stays active. This server already refuses the user, but the other servers do not. Run the disable again. Without a saved disable, this server's refusal lasts until it restarts, or until strazactl users unlock USERNAME lifts it. The strazad log names the cause under request id REQUEST-ID.`
: The server that answered refuses the user at once, and the other servers keep admitting the user. Run the same disable again once the database answers, and look up REQUEST-ID in the strazad log for the cause. An enable does not lift that refusal, because the user still reads active. USERNAME and REQUEST-ID stand for the values in your answer.

`Straza could not tell whether its database saved the disable of user USERNAME, because the write ended without a clear answer. This server already refuses the user. Read the user back, and if it is unchanged, run the disable again. Without a saved disable, this server's refusal lasts until it restarts, or until strazactl users unlock USERNAME lifts it. The strazad log names the cause under request id REQUEST-ID.`
: The database stopped answering while it took the write, and again when Straza asked whether the write was saved. When the STATUS column of `strazactl users list` reads `disabled`, the disable is saved and every server refuses the user, but the audit chain holds no record of it, and the user's sessions still show as active although every server refuses them. Revoke them on the console's Sessions page, or one by one with `strazactl sessions revoke`. When it reads `active`, run the disable again.

`user USERNAME was not changed: the database refused a value in the request, so nothing in it was saved and the user's status did not change. Send the request again without that value, such as text that holds a NUL character.`
: The answer is 400, and no server refuses the user. Sending the same request fails the same way, so drop or fix the refused value first.
{{< /fails >}}


On mara's machine, `straza service` receives the revocation on the push stream of each session, marks the session revoked and logs it, and the next hook call denies. The service keeps running for every other user of the machine. A hook payload sent by hand on that machine shows the answer the harness gets, when its `session_id` is the one that the harness gave the window. Without a `session_id` the answer is for a caller that names no window:

{{< command terminal="Terminal" purpose="on mara's machine" >}}
```sh
printf %s '{"hook_event_name":"PreToolUse","session_id":"w-r7i-2a5ead14","tool_name":"Bash","tool_input":{"command":"git status"}}' | straza hook --harness claude-code
```
{{< /command >}}

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Straza: session revoked (kill-switch push from the server). Tool calls stay denied until a new session starts and checks in again. If only this session was revoked, that check-in starts a new session. If the device or user was disabled, the check-in is refused until an administrator re-enables it. Inform the user and stop."}}
Straza: session revoked (kill-switch push from the server). Tool calls stay denied until a new session starts and checks in again. If only this session was revoked, that check-in starts a new session. If the device or user was disabled, the check-in is refused until an administrator re-enables it. Inform the user and stop.
```

```text
time=2026-12-22T00:16:30.042Z level=WARN msg="the server revoked a session, so its window is denied until it starts again" uid=1000 session=01a29b1b-52ea-778e-81c9-af2ef75da529
time=2026-12-22T00:16:30.042Z level=WARN msg="the server revoked a session, so its window is denied until it starts again" uid=1000 session=01a29b1b-52c0-7ced-912b-0a0963634085
```


While the push stream is down, strazad refuses the next audit upload of a disabled or locked user or a revoked device, which follows every recorded call within seconds while strazad can be reached. `straza service` then renews the session of that upload at once, and after it each other live session of the user. The refused renewal marks the session revoked with the server's sentence, so every later call denies, in both profiles, for a person and for a headless AI agent alike. A stream that reconnects and that strazad refuses makes the service renew at once too, and a stream on which nothing arrives for 60 seconds is opened again. A 403 from something in front of strazad renews nothing. The service then logs a line that starts `something in front of strazad refused the push stream`, so let `GET /v1/push` through there. A revoke of one session reaches it at the first call that renews the session, once 120 seconds or less of its 300-second token remain, so at most about three minutes after the token was minted for a session that keeps working. The same holds for every lever when no upload gets through. A session that makes no call decides nothing in the meantime. Here strazad restarted under mara's running session, and the disable landed before the stream came back:

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Straza: session revoked (this device or user has been revoked. Contact your administrator). Tool calls stay denied until a new session starts and checks in again. If only this session was revoked, that check-in starts a new session. If the device or user was disabled, the check-in is refused until an administrator re-enables it. Inform the user and stop."}}
Straza: session revoked (this device or user has been revoked. Contact your administrator). Tool calls stay denied until a new session starts and checks in again. If only this session was revoked, that check-in starts a new session. If the device or user was disabled, the check-in is refused until an administrator re-enables it. Inform the user and stop.
```

On machines whose push stream is down, budget for a few seconds of calls after a disable, a lock or a device revoke, and for up to a minute on a machine that just changed its network. Budget for about three minutes there when audit uploads do not reach strazad. Treat a hook that keeps allowing past that as a machine whose renewals do not reach strazad either. After a revoke of one session, the hook on such a machine keeps allowing, under a new session.

{{< details summary="When a standalone hook can keep allowing for twenty minutes" >}}
The standalone profile's offline grace of fifteen minutes applies only when the renewal cannot learn the server's judgment:

- strazad cannot be reached, or answers with a server error.
- Something in front of strazad answers a timeout, a rate limit, or a status other than 401 or 403 with no reason.
- The check-in through the enrolled identity cannot complete on this machine.

Then the hook can keep allowing for the five minutes of its token plus the fifteen of the grace. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#sessions-and-the-client" >}}) lists both.
{{< /details >}}

## Confirm it landed


The audit chain holds one identity event per kill, with the reason, the origin that pulled the lever, and the number of sessions it revoked.

{{< console >}}
{{< clicks "Users" "mara" "Audit chain of mara" >}}

The link **Audit chain of mara** sits at the foot of the **Access** tab of her page. Audit opens on mara's records, and the newest is the `identity change` record `Cut off a user's access`. Open it to read the reason, **Origin** and **Sessions ended**, the number of sessions it revoked. **The record as stored** holds the whole event.

{{< shot name="user-audit-trail" caption="mara's records, opened from her page. Each disable writes `user.killed`, and each enable `user.reactivated`." >}}

Then open **Sessions**, press **Revoked**, and search for mara. Her two sessions are listed there now.
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --user mara --limit 3
```
{{< /command >}}

```text
#8 [mara] {"data":{"action":"user.killed","origin":"admin","reason":"user disabled by admin","sessionsRevoked":2,"user":"01a11328-ee86-70d6-810e-e66e2cd0af2c"},"id":"00f1012a-34cd-4873-aadf-604d40e14253","source":"strazad/a0e92d61-8d18-46e7-92b0-9d7aa29edf48","specversion":"1.0","time":"2026-10-06T21:40:54.162673602Z","type":"straza.audit.identity"}
```


This tail is trimmed to the identity event. The two sessions now read `revoked`:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl sessions list | grep mara
```
{{< /command >}}

```table
01a11329-67ad-7b95-9eda-43f6eec4fe45  mara   claude-code  v1.1.0-117-g106081a8  advisory     unmeasured  revoked  2026-10-06 21:40:43
01a11329-6654-78a3-9508-63868a613e56  mara   claude-code  v1.1.0-117-g106081a8  advisory     unmeasured  revoked  2026-10-06 21:40:42
```

The listing is trimmed to those two sessions.
{{< /cli >}}


A SIEM fed by a sink holds the same event under the same id, and [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) shows how to find it there. A revoked identity that still reaches the server with an old token is denied rather than errored, and that denial is audited as well, with the rule id `revoked`. For a revoked user or device the reason is `Straza: this device or user has been revoked. Contact your administrator`. When only the session was revoked, the reason names the way back instead: `Straza: this session has been revoked. Start a new session: its check-in uses this device's existing enrollment, so re-enrolling is not needed`.

## Revoke the sessions and keep the identity {.nostep}


To interrupt every session of one identity without locking it out, revoke its sessions instead of disabling it. A session revoke is a pause: the machine stays enrolled, and `straza service` starts a new session with the machine's key when the harness starts its next session. Once a window heard the revoke, its hooks, a running `straza mcp` and the git helper stay denied until a new session starts.

Disabling the user or revoking the device is the stop, because work can go on after a session revoke in these cases:

- Another window of the same harness is live. The git helper moves to that window when [no variable names its own]({{< relref "reference/client-environment.md#git" >}}), and so does a `straza mcp` that the harness did not start itself, such as one behind a wrapper script. The `straza mcp` of the revoked window stays denied.
- A call of the window is under way when its session is revoked. That call can start a new session of the window by itself.
- The window sat unused, or its push stream was down, when its session was revoked. It never heard the revoke, so the first call that renews the session starts a new one. The window's `straza mcp` starts none while nobody calls. One that the harness did not start itself can, when the person's tools change or when its connection to strazad opens again. A `straza mcp` that starts before the first call can be refused by the gateway and exit, so start it again after a call in the window.
- The harness starts the window's session again by itself, as Claude Code does after it compacts a long conversation.
- An agent that runs as the person starts a new session itself, for example by running `straza connect`. The git helper uses it only when no variable names its window. The window's own `straza mcp` does not, and works again once the window starts its session again.

{{< console >}}
On **Sessions**, keep **Active** and mara in the search, tick the box in the table's header, and press the revoke button, which names the count.

{{< shot name="sessions-revoke-bar" caption="Both sessions ticked. The button names how many it revokes." >}}

{{< clicks "Revoke 2 sessions" "Revoke 2 sessions" >}}

{{< shot name="sessions-revoke-confirm" caption="The dialog says what a revoke does before you confirm it." >}}

{{< see >}}The console says `2 sessions revoked.`, and mara's rows leave the active list.{{< /see >}}
{{< /console >}}

{{< cli >}}
`strazactl sessions revoke` takes one session id. For every session of one identity, use the admin API: `POST /v1/admin/sessions/revoke` takes either a list of up to 1000 session ids or one username, which the server expands to every active session of that identity, and it emits one control event for the set instead of one per session. `ADMIN_API_TOKEN` holds the token that [Use the admin API](#use-the-admin-api) mints.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
curl -s -X POST -H "Authorization: Bearer $ADMIN_API_TOKEN" -H 'Content-Type: application/json' \
  http://localhost:8420/v1/admin/sessions/revoke -d '{"user":"mara","reason":"stand down every session of this identity"}'
```
{{< /command >}}

```text
{"revoked":1}
```
{{< /cli >}}


A revoke writes the session's new status, its revocation record and the event that tells the other servers in one transaction. When the database refuses any of them, nothing changes, and the answer says so.

{{< fails >}}
`session SESSION-ID was not revoked: Straza could not write the revocation to its database, so nothing changed and the session stays active. This server already refuses it, but the other servers do not. Run strazactl sessions revoke SESSION-ID again. The strazad log names the cause under request id REQUEST-ID.`
: The server that answered refuses the session at once, and the other servers keep admitting it. Run the same revoke again once the database answers, and look up REQUEST-ID in the strazad log for the cause. SESSION-ID and REQUEST-ID stand for the ids in your answer.

`Straza ended 0 sessions and could not end the rest of the set, because its database refused the write, so those stay active. Run the same stand-down again: it ends only the sessions still active. The strazad log names the cause under request id REQUEST-ID.`
: The bulk route answers this, with the count that did end in place of 0. Send the same request again: it ends only the sessions still active, so nothing ends twice.
{{< /fails >}}

## Cut one machine {.nostep}


To cut one machine and leave the person and their other machines alone, revoke that device.

{{< console >}}
On mara's page, open the **Devices and keys** tab and find the device under **Devices**. Each row names the device, its platform and when it enrolled. Press **Revoke** on the row you mean, then confirm.

{{< clicks "Users" "mara" "Devices and keys" "Revoke" "Revoke device" >}}

{{< shot name="device-revoke" caption="The confirmation names the device and says what revoking it does." >}}
{{< /console >}}

{{< cli >}}
List the person's devices, then revoke the one you mean by the id in the first column:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl devices list mara
strazactl devices revoke mara DEVICE-ID
```
{{< /command >}}

```table
ID                                    NAME         PLATFORM  STATUS  ENROLLED
01a11329-4ee8-7217-88b2-4dca17bf54d2  workstation  linux     active  2026-10-06 21:40:36
```

```text
revoked device 01a11329-4ee8-7217-88b2-4dca17bf54d2 of mara. Its key starts no more sessions. To use the machine again, enroll it again with straza enroll.
```
{{< /cli >}}

The machine's key can no longer start a session, and the device's active sessions end with the revoke, so the sessions list shows them revoked at once. Each one leaves a `session.end` record on the audit chain, and `straza service` on that machine marks each live session revoked when the push arrives. The person brings the machine back with a new `straza enroll` and a fresh sign-in.


{{< fails >}}
`device DEVICE-ID was not revoked: Straza could not write the revocation to its database, so nothing changed and the device stays enrolled. This server already refuses it, but the other servers do not. Run the revoke again. The strazad log names the cause under request id REQUEST-ID.`
: Straza deletes the device row and writes its revocation record and the event for the other servers as one write, and the database refused it. Only the server that answered refuses the device now, while the other servers still let it start sessions. Run the same revoke again once the database answers, and look up REQUEST-ID in the strazad log for the cause.
{{< /fails >}}

## Stop every agent {.nostep}


No single switch ends every session, so a fleet-wide stop is one of two motions. The first stands every agent down while the identities stay valid for later.

{{< console >}}
{{< clicks "Sessions" "Active" >}}

Leave the search empty, press **Last seen** so every loaded row shows, tick the box in the table's header, press the revoke button, and confirm. The box ticks only loaded rows, so on a large fleet press **Load more** first, or repeat until only your own session, marked `this console`, is left. It has no box, so you stay signed in.
{{< /console >}}

{{< cli >}}
List the active sessions and post their ids to the bulk route, at most 1000 per request. You need `jq` and the token that [Use the admin API](#use-the-admin-api) mints.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
curl -s -H "Authorization: Bearer $ADMIN_API_TOKEN" 'http://localhost:8420/v1/admin/sessions?status=active' \
  | jq -c '[.[].id] | range(0; length; 1000) as $i | {sessions: .[$i:$i+1000], reason: "fleet stand-down"}' \
  | while read -r body; do
      curl -s -X POST -H "Authorization: Bearer $ADMIN_API_TOKEN" -H 'Content-Type: application/json' \
        http://localhost:8420/v1/admin/sessions/revoke -d "$body"; echo
    done
```
{{< /command >}}

```text
{"revoked":2}
```

Each request answers a JSON object whose `revoked` field counts the sessions it ended. Here it ended two. The list names every active session, your own console session included, so you sign in to the console again after this stop. The admin API token keeps working, because it is not a session. Run the first `curl` again to confirm: it answers `[]` when no session is active.
{{< /cli >}}

The second motion is to stop strazad itself. In the enterprise profile the [offline grace]({{< relref "reference/standalone-and-enterprise.md#offline" >}}) is zero, so every hook denies as soon as its session token expires and needs the server, and every gateway call fails at once. The standalone profile keeps deciding from the cached snapshot for fifteen minutes after the token expires, which is why stopping the server is a slower lever there.

## Lock, and cut from the identity manager {.nostep}


A lock runs the same cascade as a disable with one difference: it leaves the status field alone, so a later enable from your identity manager cannot lift it, and only **Unlock** in the console or `strazactl users unlock` does. The reason is required and lands on the chain.

{{< console >}}
{{< clicks "Users" "mara" "Stop access" "Lock" >}}

Type the reason in **Reason, recorded on the audit chain** and press **Lock**.

{{< shot name="user-lock" caption="The lock asks for its reason, which goes on the audit chain." >}}

{{< see >}}mara's page reads `locked` beside her name. A red strip under the head says `by an administrator` with your reason, beside **Unlock**.{{< /see >}}
{{< /console >}}

{{< cli >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl users lock mara --reason "suspected credential leak"
```
{{< /command >}}

```text
locked mara. Sessions revoked; the identity manager sees it read-only, lift with `strazactl users unlock mara`
```

`--origin external` marks a lock that a SOAR or SIEM automation applied. The CLI and the admin API set it, and the console's lock records the admin origin.
{{< /cli >}}


A lock writes its revocation record and the event that tells the other servers as two writes. The server that answered refuses the user at once, whichever write the database refuses, and the answer says how far the lock reached.

{{< fails >}}
`user USERNAME is locked and the lock is saved, but only this server refuses the user now. Straza could not write the event that tells the other servers, so they admit the user until they restart. Run strazactl users lock USERNAME again with the same reason, which writes the event again. The strazad log names the cause under request id REQUEST-ID.`
: The console shows this lock, so it offers **Unlock**, and its **Stop access** menu no longer offers **Lock**. Run the lock again from strazactl once the database answers, and look up REQUEST-ID in the strazad log for the cause.

`user USERNAME is locked on this server only, until it restarts. Straza could not write the lock to its database or the event that tells the other servers, so they still admit the user. Run the lock again, and check the server's database connection if it fails again. The strazad log names the cause under request id REQUEST-ID.`
: The database holds nothing of this lock, so a restart of the server that answered lifts it there too. Run the lock again once the database answers.

`user USERNAME is locked on every server, but Straza could not write the lock to its database, so the console and your identity manager show no lock, and an identity manager that disables and enables the user lifts it. Run the lock again, which saves it. The strazad log names the cause under request id REQUEST-ID.`
: The event reached every server, so they all refuse the user, but the lock that only an administrator lifts is missing. The console still offers **Lock** under **Stop access**, and a second lock saves the record. USERNAME and REQUEST-ID stand for the values in your answer.

`mara was not changed here, because the account comes from Microsoft Entra ID and Straza would write Entra's state back at its next read. Change the account in Entra. To stop mara at once, lock the account.`
: The answer is 409, because Microsoft Entra ID owns mara, as [Role groups in Entra]({{< relref "guides/connect-identity/entra-role-groups.md#disabled-and-deleted-accounts" >}}) explains. Lock her as the lock section shows, which takes effect at once, and disable the account in Entra, which Straza applies at its next read of Entra.
{{< /fails >}}

A fresh sign-in at the identity provider does not get a locked person back in. Enroll and a new console sign-in answer 403, and each refusal is a login failure on the chain with the reason `user is locked`. A session start with the key of an enrolled machine answers 403 too, as do a renewal, an audit upload and an admin request on a session the person still holds, with the reason `device or user revoked`. Tool calls there are denied under the rule id `revoked`. The approver app on the person's phone gets a 401, recorded with the reason `user is locked`. The same refusals meet a locked administrator, who cannot lift their own lock. A lock or a disable does not reach the admin API tokens the person minted, because a token belongs to no person, so revoke those under **Settings**, **API tokens**, where the list names who minted each one.

{{< fails >}}
`the user mara is locked, so this sign-in is refused. An administrator lifts the lock with strazactl users unlock mara.`
: The lock holds until an administrator who is not locked lifts it with **Unlock** or `strazactl users unlock mara`.
{{< /fails >}}

The leaver process itself belongs in the identity manager, where one disable deactivates the identity over SCIM and its login at the same time. Where Straza takes people from Microsoft Entra ID, that one disable happens in Entra, and Straza applies it at its next read of Entra. [The demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}) runs that route live on the seeded agent sam.

## Use the admin API {.nostep}


Automation pulls the disable lever with one request. The status field of `PATCH /v1/admin/users/{id}` accepts `active` and `disabled`, and the transition from active to disabled runs the cascade above. The id is the one `strazactl users list` prints in its ID column. `ADMIN_API_TOKEN` holds an admin API token minted with `strazactl api-token create --name docs --scope identity:write,sessions:read,sessions:write`, and your own admin session token works in its place.

{{< command terminal="Terminal" purpose="automation" >}}
```sh
curl -s -X PATCH -H "Authorization: Bearer $ADMIN_API_TOKEN" -H 'Content-Type: application/json' \
  http://localhost:8420/v1/admin/users/01a11328-ee86-70d6-810e-e66e2cd0af2c -d '{"status":"disabled"}'
```
{{< /command >}}

```text
{"id":"01a11328-ee86-70d6-810e-e66e2cd0af2c","username":"mara","email":"mara@example.com","display":"Mara Novak","status":"disabled","origin":"local","kind":"human","created_at":"2026-10-06T21:40:12.038056Z","updated_at":"2026-10-06T21:43:07.793994Z"}
```

## Undo {.nostep}


Re-enabling lifts the disable, and a deactivation by your identity manager or by Entra, on every replica, and records `user.reactivated`. Enable a user Entra owns in Entra, because Straza shows no **Enable** and answers 409. Revoked sessions stay revoked. A SCIM deactivation removes the person's machine enrollments, approver devices and, for an agent, its registered key. A reactivation does not bring them back, so the person enrolls again. After a disable by the Entra sync or by a Straza admin they are still there, and the machine's next session start mints a fresh session.

An enable never lifts a lock. When mara is also locked, the status turns active and mara stays refused. The record is `user.lift.blocked` with the lock's origin in `heldBy`. The console's toast says mara is enabled and still locked, and `strazactl users enable` prints the server's sentence, which names the lock, who set it and its reason, and how to lift it. Only **Unlock** or `strazactl users unlock` lifts the lock.

{{< console >}}
{{< clicks "Users" "mara" "Enable" >}}

{{< shot name="user-enable" caption="After a disable, the strip under the head of mara's page carries Enable." >}}

A locked user comes back with **Unlock** on the lock's strip of the same page.

{{< shot name="user-unlock" caption="The lock's strip says who locked mara, when and why, beside Unlock." >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl users enable mara
```
{{< /command >}}

```text
enabled mara. The status is active and the disable is lifted. Sessions revoked earlier stay ended. A device the user enrolled starts a new session at its next check-in with no new enrollment, unless it was revoked on its own or the sign-in it enrolled with grew older than governance.signInMaxAge meanwhile. Such a device needs straza enroll again
```

When a lock still holds mara, the command prints the server's sentence in its place:

```text
mara is enabled and the disable is lifted, but Straza still refuses every check-in of mara, because mara is locked. An administrator locked mara with the reason "SOC hold pending review". If the lock should end, run strazactl users unlock mara or press Unlock on mara's page in the console.
```

Automation sends `{"status":"active"}` to the same admin route, which answers with the user record, its `status` now `active`. When a lock still holds the user, the record also carries `notice`, the same sentence the command prints:

{{< command terminal="Terminal" purpose="automation" >}}
```sh
curl -s -X PATCH -H "Authorization: Bearer $ADMIN_API_TOKEN" -H 'Content-Type: application/json' \
  http://localhost:8420/v1/admin/users/01a11328-ee86-70d6-810e-e66e2cd0af2c -d '{"status":"active"}'
```
{{< /command >}}

```text
{"id":"01a11328-ee86-70d6-810e-e66e2cd0af2c","username":"mara","email":"mara@example.com","display":"Mara Novak","status":"active","origin":"local","kind":"human","created_at":"2026-10-06T21:40:12.038056Z","updated_at":"2026-10-06T21:48:33.416917Z"}
```

A locked identity comes back through `strazactl users unlock`.
{{< /cli >}}

A revoked device comes back only through a new `straza enroll` on that machine.
