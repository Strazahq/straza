---
title: Doctor and logs
description: Find out why a hook denies or a server misbehaves, from straza doctor on the agent's machine and the strazad log on the server.
summary: >-
  `straza doctor` reads one agent machine: whether it reaches the server, holds a session and
  delivers its audit, with the fix on every line that is not ok. The strazad log on standard
  error says what the server did, line by line. Neither is evidence, which lives in the
  hash-chained audit record.
pagetype: how-to
weight: 90
draft: false
tested:
  version: v1.0.0-1570-gaf326165-dirty
  platform: A throwaway standalone server in an Alpine 3.20 container on Linux, built from an uncommitted working tree, with the person omar enrolled through a straza service started with STRAZA_HOME in a home directory of his own, for doctor and straza logs, and strazad stopped for the failure case. mara's deny record was read back after the kill-switch runbook's disable on 2026-10-06 at v1.1.0-117-g106081a8, and the log settings were checked then by booting with bad values and with debug on. The enterprise boot lines were read with docker logs from the demo stack, which runs v1.1.0-104-g07d2df0e
  date: 2026-10-21
applies_to: both
who: Operator, and the person at the agent's machine
where: Terminal on the agent's machine, and the strazad log
steps: true
keywords: doctor logs correlation id debug
---


You find out why a hook denies or a server misbehaves, as the operator with the person at the agent's machine. `straza doctor` reads one agent machine, and the strazad log reads the server. At the end you know which side failed, and the line that names the fix.

Doctor says whether that machine can reach the server, hold a session and deliver its audit. The server log says what strazad did, line by line, and it is an operating record that you may rotate or lose. Evidence lives in a third place, the hash-chained and durable audit record. [Metrics and alerts]({{< relref "guides/operate/metrics-and-alerts.md" >}}) covers the counters strazad keeps for a scraper.

## Start with the symptom {.nostep}

| What failed | Start here |
|---|---|
| An agent cannot start a session or a hook fails | On that agent machine, run `straza doctor`, then `straza logs` for local hook, capture and MCP bridge errors. What `straza service` itself did, such as an audit upload that failed, is on that service's standard error, which a Mac keeps in `/opt/straza/log/service.log`. On Windows the installed service writes it to the Application event log under `straza-service`. |
| strazad has a boot failure or an endpoint fails | Read the server process, container, or Kubernetes log. Find `strazad serving`, or the earlier component that stopped boot. |
| You need the durable record of a decision, login, or administrative change | Read the audit chain, not the operational log. |


These thirteen symptoms are common ones. Each links the step whose failure help quotes the product's sentence and gives the fix.

| What you see | Where the fix is |
|---|---|
| The sign-in page answers `Invalid username or password.` for the admin | [Sign in to the console]({{< relref "evaluate/try-it-on-one-laptop.md#sign-in-to-the-console" >}}) on Your first governed session |
| `straza enroll` stops with `The browser sign-in did not finish within 5 minutes`, with `the sign-in code expired before it was approved`, or with an error that ends `connect: connection refused` | [Sign in and enroll]({{< relref "guides/govern-an-agent/enroll-a-machine.md#sign-in-and-enroll" >}}) on Enroll a machine |
| Every governed call is denied with `Straza: no active Straza session. Restart the session so straza can check in` | [Check a deny and an allow]({{< relref "guides/govern-an-agent/claude-code.md#check-a-deny-and-an-allow" >}}) on Claude Code |
| A session start is refused with `attestation level "advisory" is below the required level "managed"` | [Open a session]({{< relref "guides/govern-an-agent/claude-code.md#open-a-session" >}}) on Claude Code |
| An MCP server reads `degraded`, and its reason says `requires a credential and none is stored` or `Straza does not dial 127.0.0.1` | [Check the connection]({{< relref "guides/serve-mcp-apps/add-a-server.md#verify" >}}) on Add a server |
| An agent's MCP call is denied with `needs your own token and none is stored for you` | [Paste your own token]({{< relref "guides/serve-mcp-apps/caller-credentials.md#paste-your-own-token" >}}) on Each caller's own credential |
| strazad does not start, and its message starts `strazad: approver listen` | [The approver listener]({{< relref "reference/ports-and-network.md#the-approver-listener" >}}) on Ports and network |
| The container stops at once with `strazad cannot take the lock file straza.db.strazad.lock in the data folder /var/lib/straza (permission denied)` | [Run the standalone profile]({{< relref "guides/operate/docker.md#run-the-standalone-profile" >}}) on Docker |
| strazad refuses the database with `this strazad's migrations start at 37` | [Upgrade]({{< relref "guides/operate/backup-and-upgrade.md#upgrade" >}}) on Backup and upgrade |
| strazad refuses the database with `the database is marked dirty at migration` | [Upgrade]({{< relref "guides/operate/backup-and-upgrade.md#upgrade" >}}) on Backup and upgrade |
| strazad does not start, and its message starts `strazad: another strazad process is running on` | [Upgrade]({{< relref "guides/operate/backup-and-upgrade.md#upgrade" >}}) on Backup and upgrade |
| strazad logs `another strazad is migrating this database, so this one waits for it` and has not logged `store ready` yet | [Read the server log](#read-the-server-log) on this page |
| Your identity manager's SCIM calls get a `403` that says `token lacks scope scim:read` | [Mint a token]({{< relref "guides/connect-identity/generic-scim.md#mint-a-token" >}}) on Generic SCIM |

## Run doctor on the machine


You need the `straza` binary and a running `straza service`, the Straza background service, which holds the enrollment that `straza enroll` made. Doctor asks the service for your enrollment, sessions and audit spool, and reads this machine's own files for the rest. It never changes anything. It keeps going after a failed check, so a broken server does not hide a broken hook, and the checks that read only this machine run even when the service does not answer. Here it runs for the person `omar`, enrolled but without a harness session yet:

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
straza doctor
```
{{< /command >}}

```text
[ ok ] service     straza service v1.0.0-1570-gaf326165-dirty answers at /home/omar/.straza/service.sock and keeps keys in user custody
[ ok ] enrollment  omar (device 01a15d8e-6842-7281-9538-7998c922bc98) at http://127.0.0.1:8420, key cr_GU1wJJWlS, straza v1.0.0-1570-gaf326165-dirty
[ ok ] server      http://127.0.0.1:8420 healthy (strazad v1.0.0-1570-gaf326165-dirty, standalone profile)
[ ok ] approver    https://172.17.0.4:8443 (pin sha256/q/+fca2tzRIxC/Wkrnde88ShLVP6Qua+Di9tng51vJ8=, auto-minted cert data/approver-tls/cert.pem, expires 2029-01-18, verified from here: the surface presents the pinned key)
[WARN] session     no live session
                   → start a harness session (its SessionStart hook starts one through the Straza background service), or pipe a SessionStart payload through `straza hook`
[WARN] wiring      no harness has Straza hooks wired
                   → run `straza install claude-code` (or codex/gemini). Enterprise layouts use `straza install --managed --server <server-url> claude-code` (or codex/gemini)
[ ok ] trace       journal on, 0 records; debug off
[ ok ] audit-spool no pending audit events (no successful upload recorded yet)
```


{{< see >}}`[ ok ]` on service, enrollment and server. The warnings for session and wiring are the normal state of a machine that has not started a harness session yet.{{< /see >}}

Read the list top down, because each line stands on the one above. The lines from wiring to trace read only this machine.

| Line | What it checks |
|---|---|
| service | Whether `straza service` answers on its socket, or its named pipe on Windows, its version, and whether it keeps your key in its own account or in yours. When it does not answer, the enrollment, server, session and killswitch lines wait for it. For an installed service the line says to ask IT to reinstall Straza and where to see why it stopped. For one you run with your own `STRAZA_HOME` it says to start `straza service`. |
| enrollment | You, the device, the server this machine is enrolled with, the start of the key's thumbprint and the straza build that is running. It fails when the machine's identity changed since it was enrolled, and warns while the service waits for the server to confirm a check-in whose answer was lost. |
| server | A live probe of `/healthz` and `/version`. |
| approver | Appears only when the server advertises an approver listener. Doctor connects to it and confirms that the presented key matches the pin. |
| session, policy | One line for each live session the service holds for you, one per harness window, with how long its token stays valid. Windows unused for over an hour share one line that gives their count. A policy line replaces a session line when the server holds a newer policy that straza could not fetch, verify or store on this machine, for example on a full disk. |
| managed-content | Appears only on a managed install. It compares the managed wiring with what the server published. |
| wiring, hook-binary | Which harness has Straza hooks, and whether the binary those hooks point at still exists. A codex or gemini line joins them only when that harness is in use. |
| managed layout | Appears only on Windows, and fails when `C:\ProgramData\straza` holds a managed config while accounts other than administrators can change that folder. Straza then ignores the managed config, and the service logs `the managed config is not used` in the Application event log at each start, until an administrator runs `straza install --managed` again, which locks the folder. |
| service-log | Appears only on a Mac with the Straza package, and fails when `/opt/straza/log` is missing, is not a folder or does not belong to _straza-service. launchd then cannot start the service, and the hint gives the commands that make the folder again. |
| trace | The local decision journal that `straza trace show` prints. |
| audit-spool | Where your audit data is right now. The service holds pending records for you and uploads them on its own. A backlog that persists means that uploads fail or that you have no live session to upload with. |
| audit-dropped | Appears only when this machine lost audit before it reached strazad: the audit spool was at its limit of 32 MiB while records could not be uploaded and the oldest went, a record was too large for one upload, the service refused decide or capture calls before it could record them, or it could not write records to its spool, for example on a full disk. `straza status` shows the same count on its `audit` line. The count of records it could not write shows here while the disk is still full. It is lost when the service stops before it can write again. The hint reads `The Straza background service reports this loss to strazad with its next upload, and this check clears once strazad took it`. strazad then holds one `straza.audit.tool` record with the event `audit.dropped` that names the counts and the times. |
| killswitch | Appears with a live session, and closes the list. It says whether the service holds a connected push stream for each of your live sessions. A revoked or lapsed window holds none and is not counted. |

## Read a failing doctor


When the server is down or the URL is wrong, the server line fails. Here strazad is stopped, and the output is trimmed to the enrollment line, the failed line and the last line:

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
straza doctor
```
{{< /command >}}

```text
[ ok ] enrollment  omar (device 01a15d8e-6842-7281-9538-7998c922bc98) at http://127.0.0.1:8420, key cr_GU1wJJWlS, straza v1.0.0-1570-gaf326165-dirty
[FAIL] server      http://127.0.0.1:8420 unreachable: Get "http://127.0.0.1:8420/healthz": dial tcp 127.0.0.1:8420: connect: connection refused
                   → is strazad running? verify the URL and any TLS/proxy in between; hooks fail closed while it is unreachable (grace TTL permitting)
straza: doctor found failures (see hints above)
```


Almost every line that is not ok carries an arrow with the action. The `managed layout` line names the action in its own text, and a service line that says the request was refused gives only the reason. The command exits 1 when any line failed, so a script can gate on it, and a warning does not fail the run.

Work the list with the arrows. Fix the first failed line, run doctor again, and stop when the list is green or carries only the warnings you expect.

## Read the client error log


Hooks run where their stderr belongs to the harness, so a hook that fails cannot tell you so on the terminal. It writes one line to a local error log instead, and `straza logs` prints that log:

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
straza logs
```
{{< /command >}}

```text
no client errors recorded (log: /home/omar/.straza/state/errors.jsonl)
```

{{< see >}}`no client errors recorded`, which is the healthy answer.{{< /see >}}

The log sits in `state` under your Straza home, here omar's `/home/omar/.straza`. It holds hook, capture and MCP bridge failures as the event name, the error and a timestamp, never the payload of the call. The audit spool and its uploads live in `straza service`, which logs their failures to its own standard error, or to the Application event log when it is the installed service on Windows. The client log's cap is about one megabyte across one live file and one rotation, so the whole thing is always printable and filtering is your shell's job. Doctor reads the same file and turns a failure inside the last 24 hours into a client-errors warning, and leaves out the MCP bridge's lines that are no failure, such as the line that it connected.

The log of `straza service` gets one warning when it cannot write a record to the audit spool, `spool: an audit record could not be written`, with the error. It gets the line `spool: audit records are written again` once a record lands. When the same call is refused again and again, or an upload keeps failing the same way, the log gets one line a minute. That line is for the last one, whose time is its `last` field. Its `left_out` field counts the others that got no line.

## Read the server log


strazad writes its log to standard error and nowhere else, one JSON object per line by default. Your process manager, container runtime or Kubernetes node owns the rotation and the shipping. On Kubernetes a pod's log is gone after a redeploy, so send it to a log store if you want to look back. Each line names its pod in the field `pod`, so you can tell the replicas apart there. Two keys shape the log, the same in both profiles:

| Key | Environment variable | Values |
|---|---|---|
| `log.level` | `STRAZA_LOG_LEVEL`, or `--log-level` on `strazad serve` | `debug`, `info`, `warn`, `error` |
| `log.format` | `STRAZA_LOG_FORMAT` | `json`, `text` |

The server refuses to boot on any other value and names the accepted ones in the error. The level is fixed at boot, so changing it means a restart.


These are the boot lines of the enterprise demo stack's server, trimmed to the ones the next paragraph explains:

```text
{"time":"2026-10-06T10:26:37.162438114Z","level":"INFO","msg":"store ready","driver":"postgres"}
{"time":"2026-10-06T10:26:38.414708053Z","level":"INFO","msg":"external OIDC configured","issuer":"http://localhost:8480/realms/straza","discoveryUrl":"http://keycloak:8080/realms/straza/.well-known/openid-configuration","jit":false,"bootstrapAdmin":true}
{"time":"2026-10-06T10:26:38.468530705Z","level":"INFO","msg":"event bus ready","embedded":false}
{"time":"2026-10-06T10:26:38.479054353Z","level":"INFO","msg":"policy snapshot ready","id":"fcdeabbb17793e6b02e366baaffa47f679d7c6134fd111735c0805d0eab9968b"}
{"time":"2026-10-06T10:26:38.541285195Z","level":"INFO","msg":"sink configured","name":"elastic","type":"webhook","target":"http://elasticsearch:9200/straza-events/_doc?…","batch":0,"subjects":["straza.audit.>","straza.revocation.>"]}
{"time":"2026-10-06T10:26:39.17675033Z","level":"WARN","msg":"serving PLAINTEXT HTTP in the enterprise profile. Set server.tls.{certFile,keyFile} or terminate TLS at your ingress/LB; session tokens and admin API tokens transit this listener. The TLS and exposure guide walks both shapes","docs":"https://docs.straza.ai/guides/operate/tls-and-exposure/"}
{"time":"2026-10-06T10:26:39.177374693Z","level":"INFO","msg":"approver surface serving","addr":"[::]:8443","publicUrl":"https://127.0.0.1:8443","pin":"sha256/FWLhewF1uqb8mj2+J0OTVM2TuIE8vNQdt5lYjwWmpy4=","cert":"/var/lib/straza/approver-tls/cert.pem","certExpires":"2028-12-29T16:18:42Z","autoMinted":true}
{"time":"2026-10-06T10:26:39.177416683Z","level":"INFO","msg":"strazad serving","addr":"[::]:8420","profile":"enterprise","publicUrl":"http://localhost:8420","tls":false,"version":"v1.1.0-104-g07d2df0e"}
```


In the enterprise profile, store, event bus and snapshot are the three things a server needs before it can decide anything. A boot that stops before `strazad serving` names the one that failed. The OIDC line names the identity provider people sign in through, and strazad logs it also when that provider is down.

- The sink line shows the redaction rule of the whole log. A target URL is printed as scheme, host and path, and its query string, where a credential could sit, is replaced by a marker.
- A plaintext warning fires in the enterprise profile whenever the main listener has no TLS.
- The approver line names the facts a phone enrollment stands on.
- Last comes the serving line with the version. Comparing it with `straza doctor` on a client is the quickest check that both sides run the build you think they run.


When the Postgres database or the external NATS does not answer yet, for example because it is still starting, strazad waits for it before `store ready` or `event bus ready`. It tries again every 2 seconds for up to 60 seconds, first for the database and then for NATS, and writes one `warn` line at the first miss. A SQLite store and the embedded NATS are not waited for.

| Log line | What it means |
|---|---|
| `strazad cannot reach its database at <host>:<port> yet` | The connection was refused, the name did not resolve, the dial timed out, or Postgres answered that it is still starting. The line names the host and port of `store.dsn` and never its password. |
| `strazad cannot reach NATS at <url> yet` | No NATS server took the connection, the name did not resolve or the dial timed out. The line prints each server of `events.url` without its user and password. |
| `strazad reached NATS at <url>, but its JetStream does not answer yet` | NATS took the connection and JetStream did not answer. A NATS started without JetStream looks the same. |

Each of these lines ends `It tries again every 2 seconds for up to 60 seconds and then stops.` When the database or NATS answers within that time, the boot goes on with no further line. Otherwise strazad stops, and its last line on standard error is `strazad:` followed by one of these sentences, which name the fix:

| Sentence | When |
|---|---|
| `the database at <host>:<port> did not answer for 60 seconds (<error>), so strazad stopped. Check that Postgres runs and that store.dsn names it, then start strazad again` | After the wait |
| `NATS at <url> did not answer for 60 seconds (<error>), so strazad stopped. Check that NATS runs and that events.url names it, then start strazad again` | After the wait |
| `NATS at <url> answered, but its JetStream did not for 60 seconds (<error>), so strazad stopped. Check that NATS runs with JetStream enabled and that strazad's user may use it, then start strazad again` | After the wait |
| `the database at <host>:<port> refused strazad's sign-in (<error>), so strazad stopped. Check the user and password in store.dsn, then start strazad again` | At once, with no wait |
| `NATS at <url> refused strazad's credentials (<error>), so strazad stopped. Check the user, password or token in events.url, then start strazad again` | At once, with no wait |
| `NATS at <url> answered, but JetStream is not enabled for the account strazad signs in with (<error>), so strazad stopped. Enable JetStream for that account, then start strazad again` | At once, with no wait |
| `strazad was asked to stop while it waited for its database at <host>:<port>` | A stop signal during the wait |
| `strazad was asked to stop while it waited for NATS at <url>` | A stop signal during the wait |

Any other error, such as a TLS alert for a refused client certificate, also stops strazad at once. When the NATS connection fails that way, the sentence starts `events: connect <url>:`. For the database it is the error Postgres or the network gave.


strazad does not wait for the identity provider that `oidc.issuer` names. At start it asks for the provider's discovery document once, for at most 8 seconds, and starts without an answer. Then it asks again after 5 seconds, and after longer and longer waits of up to a minute, until the provider answers:

| Log line | What it means |
|---|---|
| `strazad cannot reach the identity provider <issuer>` | Written at `warn` level at start, and then at most once in ten minutes with the newest cause. Nobody can sign in through the provider yet. Enrolled machines, agents with a key, running sessions and the emergency sign-in work. Check that the provider runs and that the strazad host can open the address in the line. |
| `The identity provider at <issuer> answers, so people can sign in through it.` | Written once at `info` level when the provider answers after such a start. You need no restart. |
| `The identity provider at <issuer> answers with a configuration strazad cannot use` | Written at `error` level at most once in ten minutes. The provider was down at the start, and the document it serves now names another issuer or no usable `jwks_uri`. Correct the document at the provider, which needs no restart, or correct `oidc.issuer` or `oidc.discoveryUrl` and restart strazad. |
| `strazad could not read the signing keys of the identity provider <issuer> again` | Written at `warn` level at most once in ten minutes, with the cause. Sign-ins go on with the keys strazad has, and a key that you removed at the provider stays valid until a read works. Check that the provider runs and that the strazad host can open the address in the line. |

When the provider answers at the start with such a document, strazad stops, and its last line on standard error names the mismatch and the fix.

strazad keeps the provider's signing keys once it has them, so most sign-ins work while only strazad's connection to the provider is down. A sign-in that needs a key strazad does not have is answered with 503 then. The log gets an `error` line for it that starts `Straza cannot check this sign-in right now`, with the address and the reason in its `cause`. strazad reads the discovery document once, so restart strazad after the provider moved its keys to another address.

strazad reads the provider's signing keys again every ten minutes, so a key that you remove there stops working with the next read that works, normally after about ten minutes. Sessions that began under it go on, so if somebody stole the key, revoke those sessions as well. After a read that worked it does not ask for them again for ten seconds. A sign-in under a key that the provider made in those seconds is refused with `login not accepted`, and it works a moment later.


Once the database answers, strazad applies the migrations the database has not seen. It logs one `info` line for each before `store ready`, such as `applying migration 53 of 55`. A boot with nothing to migrate logs none. On Postgres, when another strazad is migrating the same database, this one logs `another strazad is migrating this database, so this one waits for it` and waits until that one is done. strazad sets no time limit on this wait. A stop signal ends the wait or the migrations:

| Sentence | When |
|---|---|
| `strazad was asked to stop before it migrated the database, so nothing changed` | A stop signal before strazad starts to migrate, also during the wait for another strazad |
| `strazad was asked to stop while it migrated the database, so the database is at migration 53 now. The next start goes on from there` | A stop signal during the migrations, after the migration that was running is done |

A migration that fails is rolled back, and [Upgrade]({{< relref "guides/operate/backup-and-upgrade.md#upgrade" >}}) on Backup and upgrade quotes its sentence.


Every request gets a correlation id. strazad takes it from the `X-Request-Id` header when the caller sent a sane one, and mints one otherwise. The server echoes it in the response header, puts it in the body of a 5xx answer, and writes it as `correlation_id` on that answer's log line. Some other lines, such as `audit batch:`, do not carry it. When you report a server error, quote that id.

A person who closes the browser window while strazad works on their request leaves the `warn` line `the caller ended the request before strazad answered`. It needs nothing from you.

The per-request access record exists only at `debug` level, and the probes `/healthz`, `/readyz` and `/metrics` never appear in it. The `info` default therefore stays quiet on a healthy server.


Sixteen server lines mean that an audit record may be missing from the chain:

| Log line | What it means |
|---|---|
| `audit record lost: every attempt` | The database could not take the record it names four times, under `governance.auditBackpressure: drop-with-counter`, the standalone default. |
| `audit record lost: the database refused the record itself` | The database refused the record as a row. That is a strazad defect to report. |
| `audit record not confirmed` | The write of the record ended without an answer. Search the chain for its id before you treat it as lost. |
| `the outcome record of a gateway call could not be queued` | The audit queue was full when a call to an MCP server ended, under `governance.auditBackpressure: block`. The call ran and its allow record is on the chain, with no outcome record after it. The line names the call's id. |
| `audit records lost at shutdown` | strazad could not write this count of records before it stopped. The line is their only trace, because `straza_audit_lost_total` starts at zero in the next process. |
| `audit batch: spooled records that name one session were refused` | One upload held records that name a session of another user or another device, an unknown session, or a value that is not a session id. The line says which, and gives their count and the first one's id. The audit log holds the same in an `audit.refused` record. |
| `audit batch: an upload of more than 1000 records was refused with 413` | Something other than a straza client sent an upload of more than 1000 records, so strazad stored none of them. A straza client never sends more than 1000, so find out what sent it. |
| `audit batch: N spooled records were stored with their data omitted` | An upload held more than 65,536 JSON values, so the records past that budget keep their envelope, who acted, on what, the outcome and `dataOmitted` with their size and SHA-256, and lose their other fields. A straza client's upload holds far fewer, so find out what sent it. |
| `outbox: a record could not be written after one retry` | strazad could not write the admin, identity or authentication record the line names by subject and action, even on a second try, so the change stands without its record on the chain. `straza_outbox_records_lost_total` counts it. The same line for an approval record starts `approval: the record could not be written after one retry`. |
| `strazad stops while a background worker is still writing` | strazad waited 12 seconds at its stop for a background worker, such as the key janitor or the session janitor, to write the audit record of a change it had made, and the worker had not finished. The record may be missing. Check that the database answers, then compare the newest session, signing key and draft changes with the audit log. |
| `device revoke: the revoke committed but the device's sessions could not be listed` | A device revoke committed although its answer was lost, and the read of the device's sessions before it had failed, so the sessions it ended have no `session.end` record. The line names the device and the user, and `straza_outbox_records_lost_total` counts it. The sessions list shows which of the user's sessions are revoked. |
| `outbox row set aside` | The event bus refused the outbox row it names by id, subject and size as larger than its `max_payload`, which the line also gives, so its record never reaches the chain or the sinks, and every later record is published. The row stays in `events_outbox` with `attempts` -1, and `straza_outbox_set_aside_total` counts it. strazad cuts each record to 256 KiB when it writes it, so raise a `max_payload` below that on the NATS server and then run `UPDATE events_outbox SET attempts = 0 WHERE attempts = -1`, which lets the relay publish the rows it set aside, or else report the line. |
| `The event bus lost audit records that it had confirmed` | strazad found records in its database that NATS had confirmed and that never reached the chain, and sent them again. `records` gives their number, and `straza_audit_resent_total` counts them. They land at the end of the chain with their own time. The chain needs nothing from you. Find out whether the NATS node lost power, its volume was replaced, or the audit stream was full, which `events.auditStreamMaxBytes` sets. When the line repeats without any of these, look at that volume. |
| `An audit record does not reach the audit log` | strazad sent this record three times, it is still missing, and strazad gave up. `outbox` is the id of its row in `events_outbox`, `type` is the record's type, and `straza_audit_lost_total` counts it. NATS lost it each time, so check the NATS server and its volume, and raise `events.auditStreamMaxBytes` when the stream is full. Then run `UPDATE events_outbox SET published = FALSE WHERE id = '<id>'`, which lets the relay send the row once more. Do it before `governance.outboxBulkRetention` ends, 48 hours by default, because the row is deleted then. |
| `The audit log could not be compared with the records that strazad sent` | The database or NATS did not answer the pass that looks for lost records. The next one, five minutes on, tries again. If the line repeats, check that both answer. Until a pass gets through, strazad sends no lost record again, and it deletes no audit record from `events_outbox` that it has not compared, so the table grows. |
| `strazad has not been able to compare the audit records it sent with the audit log for` | The line goes on with a duration, one hour or more, and comes at most once an hour. Either records still wait in the database for NATS to take them, or the chain is behind with the records that NATS holds, so strazad cannot tell a late record from a lost one. Until then it keeps the records in `events_outbox`, and that table grows. Check that NATS answers and the load on Postgres. After an upgrade of a large install the line can also mean that the first comparison still works through the records of the last 48 hours. `straza_audit_compared_age_seconds` shows whether the age falls. |

Two more lines belong to `governance.auditBackpressure: block`, the enterprise default, and a third follows once the audit queue is full:

| Log line | What it means |
|---|---|
| `audit queue waiting for the database` | strazad holds its audit queue until the database answers, and new decisions wait once the queue is full. |
| `audit queue moving again` | The database took the record, and the queue is being written. |
| `fail-closed: internal failure answered as a deny`, with a cause that begins `the audit queue stayed full` | The queue is full, and this decision was refused. A refused tools/list logs the refusal sentence itself. |


At start strazad writes one line with its memory budget, and before it one with the memory limit when it finds a limit on its container or service and `GOMEMLIMIT` is not set. One line says that the budget was full, one names a NATS version to upgrade, and the rest say that audit records are late:

| Log line | What it means |
|---|---|
| `strazad found a memory limit on its container or service` | Written once at start, at `info` level. strazad set Go's memory limit to four fifths of the limit it found, and the line gives both in bytes. When the line is missing, strazad found no limit or `GOMEMLIMIT` is set. |
| `strazad admits requests up to a memory budget of` | Written once at start, at `info` level. Under a 512 MiB limit it reads `strazad admits requests up to a memory budget of 204 MiB in flight, half of its Go memory limit of 409 MiB.` The budget is the memory that requests in flight may hold together: on the MCP gateway with the answers of their servers, on `POST /v1/decide`, on the drafts routes and on the import of an OpenAPI file. With no memory limit the line reads `strazad found no memory limit, so its memory budget for requests in flight is 204 MiB, the budget of a 512 MiB pod. Set GOMEMLIMIT to raise it.` |
| `strazad refused requests, because its memory budget for requests in flight was full` | Written at `warn` level at most once a minute, for example `strazad refused requests, because its memory budget for requests in flight was full: 204 MiB, half of its memory limit of 409 MiB. Refusals since this line was last written: 9 at the gateway, 3 at the decision route, 0 for drafts, 0 for imports and 2 for answers of servers. The callers were told to retry. Raise strazad's memory limit if this line repeats for the gateway or the decision route. A draft that is refused again is better split into smaller drafts. An answer that is dropped again needs a smaller page or a filter in the call, or a higher memory limit.` The refused requests were never decided, so they have no audit record. A dropped answer belongs to a call that was sent, and the call's outcome record has `errorClass` `memory_full`. Refusals that come within the minute after a line are written in one more line at the end of that minute, so the counts of these lines add up to `straza_memory_refused_total`. [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) shows how the memory limit sets the budget. |
| `The relay is holding audit records back` | More bytes of audit records arrived than the relay's budget for one second, which the line gives as `budgetBytesPerSecond`. The records wait in the database and are chained in order. Audit uploads get `429` while the relay holds records back, and the clients send them again from their spools. Revocations and policy changes are not held. The line comes at most once a minute. If your fleet did not grow, look in Audit for a session that uploads large records. A higher memory limit on strazad raises the budget. |
| `relay: drain` | The relay could not move records from the database to NATS, and it tries again each second. When NATS did not take a record, the line names that record by id and subject, and it and records queued behind it wait in the database. A line that names no record is a failed read or write of the database. When `/readyz` shows `bus` as `unavailable` too, NATS or its stream `STRAZA_EVENTS` is away. The relay catches up once NATS is back, and a deleted stream comes back when strazad starts. |
| `relay: drain`, on every line the same record with `nats: no response from stream`, while `/readyz` shows `bus` as `ok` | NATS works and no stream takes that record's subject. Restart strazad first, because it sets up its streams and their subjects again when it starts. If the same record is still named afterwards, look at its subject. The streams take subjects that start with `straza.audit.`, `straza.policy.`, `straza.revocation.`, `straza.apps.` or `straza.identity.`. Do not set a record on one of these aside: a running replica learns of a revocation or a policy change only from NATS, and an audit record that is set aside never reaches the chain. Check the stream on the NATS server and report the line. A record on any other subject is one strazad does not write. Read its row in `events_outbox`, run `UPDATE events_outbox SET attempts = -1 WHERE id = '<id>'` so that the relay skips it and publishes the records behind it, and report the line. |
| `The audit consumer stopped at an error and is started again` | The worker that writes the chain stopped, in most cases because NATS was away, and the records wait in the stream. strazad starts it again after a pause that doubles from 1 to 32 seconds and goes back to 1 second once the worker has run for a minute. The line also comes when the stream `STRAZA_AUDIT` or the worker's consumer in it was deleted. strazad makes the consumer again each time it starts the worker, and it makes the stream only when strazad itself starts, so restart strazad when the stream is gone or where NATS runs inside it. Records that were in a deleted stream and not yet chained are sent again once the stream is back. The same line for captured prompts and replies starts `The conversation consumer stopped`. |
| `The audit consumer cannot start, because NATS cannot read the position it saved for it` | After a full disk or a hard kill, NATS can fail to read the file with the position of the consumer `audit-chain`. The records wait in the stream, none is lost, and the chain stands still until you act. Make sure first that the NATS volume has free space and takes writes, because NATS answers the same while it cannot write there. Then move the folder of that consumer away. The commands below this table do that for NATS in Docker and for the chart's NATS. Where NATS runs inside strazad, the folder is `nats/jetstream/$G/streams/STRAZA_AUDIT/obs/audit-chain` in the data directory. `$G` is the folder's real name, so put the path in single quotes in a shell. strazad tries again at least every 32 seconds, makes the consumer again without a restart, and skips the records that the chain already has. The same line for recorded prompts and replies starts `The conversation consumer cannot start`, and for a sink it starts `The sink <name> cannot start`. Each line names its own stream and folder, and the same step heals it. A sink then sends its receiver everything again that the stream still holds. |
| `The NATS server runs version`, followed by `which can run out of memory` | Written at `warn` level each time strazad connects to a NATS server older than 2.12.14, or from 2.14.0 to 2.14.3. While strazad deletes old copies of recorded text, once an hour, such a server keeps in memory each part of the stream that a delete touched, and it can be killed for memory. Upgrade it to 2.14.4 or newer. Stop it the normal way for that, because after a hard kill it goes through every deleted message at its next start and needs even more memory. |
| `relay: drain`, or `strazad cannot reach NATS at` when strazad starts, while the NATS container is killed for memory each time it starts | This follows a hard kill of a NATS server older than 2.12.14, or from 2.14.0 to 2.14.3. It goes through every deleted message of the stream at its start, which can take more memory than its limit allows. Give it a memory limit of 2Gi for one start, or start a fixed version, 2.14.4 or newer, on the same volume. Neither loses a message that the stream still holds. |
| `readiness: the audit relay has failed for 30 seconds and got no record through` | New audit records wait in the database and none reaches the chain, and `/readyz` answers 503, so a readiness check in front of strazad sends it no calls. The warn lines that start with `relay: drain` name the cause, and `readiness: the audit relay works again` follows once records flow. strazad writes both lines when `/readyz` is asked, so a host with no readiness check has only the `relay: drain` lines. |
| `readiness: the audit consumer has failed for 30 seconds and wrote no record to the chain` | The worker that writes the chain has failed for 30 seconds, so new audit records wait and none reaches the chain, and `/readyz` answers 503 with `chain` as `unavailable`, so a readiness check in front of strazad sends it no calls. The warn lines that start with `audit: append batch` name a write that the database refused, and the error lines that start with `The audit consumer stopped` or `The audit consumer cannot start` name a failure to read the stream. `readiness: the audit consumer works again` follows once the worker writes a record, or once no record waits for the chain on any replica. strazad writes both lines when `/readyz` is asked. |


These commands move the folder of the consumer `audit-chain` while NATS runs. The NATS image has no shell, so each command starts a helper on the NATS volume. For another consumer, put the stream and the folder from its log line into the command. The moved folder stays at the top of the volume. NATS does not read it there, so you can leave it.

In Docker, `<nats-container>` is the name of the NATS container in `docker ps`:

```sh
docker run --rm --volumes-from <nats-container> busybox:1.36 \
  mv '/data/jetstream/$G/streams/STRAZA_AUDIT/obs/audit-chain' /data/audit-chain.moved
```

On Kubernetes, the names are those of the release `straza` in the namespace `straza`. Only one node at a time can mount the claim `data-straza-straza-nats-0`, so the helper pod runs on the node of the NATS pod:

```sh
node=$(kubectl -n straza get pod straza-straza-nats-0 -o jsonpath='{.spec.nodeName}')
kubectl -n straza run nats-folder --rm -i --restart=Never --image=busybox:1.36 --overrides='{
  "spec": {
    "nodeName": "'"$node"'",
    "volumes": [{"name": "data", "persistentVolumeClaim": {"claimName": "data-straza-straza-nats-0"}}],
    "containers": [{
      "name": "nats-folder",
      "image": "busybox:1.36",
      "command": ["mv", "/data/jetstream/$G/streams/STRAZA_AUDIT/obs/audit-chain", "/data/audit-chain.moved"],
      "volumeMounts": [{"name": "data", "mountPath": "/data"}]
    }]
  }
}'
```

## Know what the log is not {.nostep}


The log is operational and never evidence. Evidence lives in the audit record. Every decision, admin change, login and identity event becomes one CloudEvent that a consumer appends to a hash-chained table, where each record's hash covers the previous hash and its own bytes. Sinks deliver the same records to your SIEM.

Deleting the log loses nothing you would show an auditor. Deleting a chain record breaks the chain, and `strazactl audit verify` names the sequence number where it broke.

This is a deny record for the person `mara`, whom the [Kill-switch runbook]({{< relref "guides/operate/kill-switch-runbook.md" >}}) stops, read back with `strazactl audit tail --user`:

```text
#50 [mara] {"data":{"app":"","command":"git status","effect":"deny","event":"tool.pre","harness":"claude-code","reason":"Straza: session renewal was refused: this device or user has been revoked. Contact your administrator","ruleId":"","session":"01a1132b-84c8-7033-ae15-019d95d7c482","setName":"","snapshot":"aee645782dad8a6bfdf2509f758ac89ede9facd3ad1a37768dbafb6382f53970","tool":"shell.exec","user":"01a11328-ee86-70d6-810e-e66e2cd0af2c"},"id":"27a9b016-81c7-451c-bf3b-1afde4993087","source":"straza","specversion":"1.0","time":"2026-10-06T21:48:14.820020941Z","type":"straza.audit.tool"}
```


A deny record carries the session, the user, the harness, the event kind, the tool and the exact shell command or MCP tool name. It also carries the effect, the rule and PolicySet that decided, the reason the agent saw, and the snapshot id the decision ran against. A gateway record adds the MCP call arguments, capped at 8 KiB with a truncation flag. A tool record adds the tool's input the same way.

Neither the log nor these records carry a person's prompt or a model reply. A tool record does carry the tool's input, and for a spawned subagent that input is the prompt the agent wrote for it. Recorded conversation turns exist only when a PolicySet turns recording on, and they land as their own event types. A sink skips them by default and gets them when its subjects name them or hold a wildcard such as `straza.audit.>`.

Upstream credentials never enter either surface. Sink and bus URLs are redacted before they are printed, and secrets stay in the credential store.


Nothing on this page needs undoing, because doctor reads and never writes. When you remove `log.level` from the file, the log level goes back to `info` at the next restart. [Evidence and audit]({{< relref "concepts/evidence.md" >}}) explains the audit chain, and [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) forwards it.
