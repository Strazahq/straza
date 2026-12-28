---
title: Metrics and alerts
description: Scrape strazad's metrics with a token, read what each one counts, and alert on the counters that mean a person must act.
summary: >-
  strazad serves its own counts at `/metrics` in the Prometheus text format, labelled by server,
  sink, route, status, effect, lane and door, never by session or user. Set `server.metricsToken` and
  scrape every replica at its own address. Alert on the counters that mean a person must act,
  such as lost audit records.
pagetype: how-to
weight: 92
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: An Alpine 3.20 container with a standalone strazad, where the /metrics answer of a fresh boot, the answer after one request to /version, and both requests of the token step against a server started with STRAZA_METRICS_TOKEN were run with curl on the default address. The Prometheus scrape job and the alert rules were written from the metric names and the Prometheus configuration page and were not loaded into a Prometheus server
  except: the Prometheus scrape job and the alert rules, never loaded into Prometheus
  date: 2026-10-06
applies_to: both
who: Operator
where: strazad config file and your Prometheus server
steps: true
keywords: metrics prometheus alerts scrape monitoring metricstoken counters
---


strazad counts what it decides, what it records and what it delivers, and serves those counts at `/metrics` on its main listener in the Prometheus text format. This page sets a token on that endpoint, points Prometheus at it, says what each metric counts, and names the conditions worth an alert. /metrics labels its counts by MCP server, sink, route, status, effect, lane and door. No metric names a session or a user. The endpoint carries only Straza's own series, with no Go runtime or process metrics beside them, and the approver listener on port 8443 does not serve it.

## Set a metrics token


`/metrics` answers anyone who reaches the main listener until you set `server.metricsToken`. With a token set, every scrape must send it as a bearer token. Generate a long random value and put it in the config file on every strazad host:

```yaml
server:
  metricsToken: REPLACE_WITH_THE_GENERATED_VALUE
```

`openssl rand -hex 32` prints a value that fits. The environment variable `STRAZA_METRICS_TOKEN` sets the same thing, and on the Helm chart the key goes in `configYaml`. Restart strazad after the change, because it reads the token at boot.


{{< command terminal="Terminal" purpose="on the strazad host" >}}
```sh
curl -s http://127.0.0.1:8420/metrics
curl -s -H "Authorization: Bearer $STRAZA_METRICS_TOKEN" http://127.0.0.1:8420/metrics | head -3
```
{{< /command >}}

{{< see >}}The first request answers 401 with `{"error":"metrics token required (server.metricsToken)"}`. The second prints the start of the metrics, beginning with `# HELP straza_approvals_unroutable_total`.{{< /see >}}

A token does not make the endpoint fit for a public ingress. Scrape it over the private network, as [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md#decide-what-faces-the-internet" >}}) explains, and read [Hardening]({{< relref "security/hardening.md" >}}) for the rest of the server's exposure settings.

## Point Prometheus at every replica


Each strazad process keeps its own counts, and they start at zero when it starts. Scrape every replica at its own address, so a counter never jumps between two processes behind a load balancer. This scrape job reads the token from a file on the Prometheus host:

```yaml
scrape_configs:
  - job_name: straza
    scheme: https
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/straza-metrics-token
    static_configs:
      - targets: ["straza-1.internal:8420", "straza-2.internal:8420"]
```

Drop `scheme: https` for a main listener without TLS on a trusted network. On Kubernetes, discover the pods.


A fresh server shows its counters without labels at zero and its two storage and two memory gauges. A labelled series appears with the first event it counts, so `straza_pdp_decisions_total` is absent until strazad has decided something. After one request to `/version`, the request counter reads:

```text
straza_http_requests_total{route="GET /version",status="200"} 1
```

## Know what each metric counts


The route label is the route pattern strazad matched, such as `GET /version`, `POST /v1/decide` or `/mcp`, and a dash when no route matched. Two gauges are measured when strazad starts and then once an hour.

| Metric | What it counts |
|---|---|
| `straza_pdp_decisions_total` | By `effect`. Decisions strazad makes itself, `allow` or `deny`. They come from `POST /v1/decide`, which a client calls for a rule that needs a person's approval or a server check, and from the MCP gateway. A hook that decides from its local snapshot does not count here. |
| `straza_pdp_decision_seconds` | By `effect`. How long those decisions took, as a histogram from 20 microseconds to 100 milliseconds. |
| `straza_failclosed_total` | By `lane`. Internal failures answered as a deny, with `hook` for `/v1/decide`, `gateway` for a call to an MCP server on `/mcp`, `native` for Straza's own tools on `/mcp`, such as `straza__approval_request`, and `simulate` for a policy simulation whose classifier failed. A failed approval service, fingerprint or classifier counts, and so does a record the full audit queue refused under `block`. Policy denies and approval outcomes never count. |
| `straza_gateway_throttled_total` | By `app`. Tool calls the gateway refused because one session called one MCP server faster than the server's `straza.limits.rps` allows, or because all sessions of one user together called it faster than five times that rate. A remote server or a REST API server whose manifest sets no rate gets 20 calls a second for each session and 100 for each user, and a server on another runtime without one has no limit. The drafting tools of the built-in `straza` server have their own limits: two calls a second for one session, and one submitted draft every ten seconds for one person. |
| `straza_gateway_replies_withheld_total` | By `app`. Tool replies the gateway withheld because they held the credential Straza injects for that server. Each one also leaves a deny record and a critical `credentialEcho` verdict on the audit chain, so alert on any increment. |
| `straza_gateway_catalog_oversize_total` | Catalog builds with more tools than `apps.catalog.warnSize`, 100 by default. The warning in the log names the role. |
| `straza_approvals_unroutable_total` | Approval requests denied at once because nobody could decide them: the rule names no approver role, and no person behind the requester can decide, such as for an agent with no sponsor or a disabled one. A rule whose approver role has no holder is not counted here, because its request still opens and waits. |
| `straza_audit_lost_total` | Audit records strazad took in and could not confirm as written to the database, and records that are still missing from the audit log after strazad sent them again three times. It starts at zero in each process. |
| `straza_audit_resent_total` | Audit records that the event bus had confirmed and lost before they reached the audit log, and that strazad sent again from its database. A record that is sent again twice counts twice. It starts at zero in each process. |
| `straza_audit_dropped_total` | Audit records dropped because the in-memory audit queue was full: any record under `governance.auditBackpressure: drop-with-counter`, and under `block` only the outcome record of a gateway call that already ran. |
| `straza_audit_compared_age_seconds` | Age of the point up to which strazad has compared the audit records it sent with the audit log. It normally stays under ten minutes. While it grows, strazad keeps the published records in `events_outbox`, so that table grows too. Only the replica that does the comparison exports it, so take the maximum over your replicas. |
| `straza_audit_refused_total` | Records a client uploaded that `POST /v1/audit/batch` refused, because the session they name is not a session id, is unknown, or belongs to another user or device. The client has deleted them. |
| `straza_outbox_records_lost_total` | Admin, identity, authentication and approval records, identity events and a user revoke's event that strazad could not write to its database even after one retry. The change each one records stands without it on the audit chain, and each leaves one error line that names it, so any increment is a gap to look into. It also counts once a device revoke whose answer was lost while the device's sessions could not be read, so their `session.end` records are missing. The refusal record of an approver phone is not counted, because the phone's next refused request writes it again. It starts at zero in each process. |
| `straza_outbox_set_aside_total` | Rows of the database outbox that the relay set aside, because the event bus refused them as larger than its maximum message size, 1 MiB by default. Such a row stays in the outbox, and its record never reaches the chain or the sinks, while every later record is published. strazad cuts each record to 256 KiB when it writes it, so only an external NATS server whose `max_payload` is below 256 KiB, or a row written past strazad, counts here. It starts at zero in each process. |
| `straza_sink_deadletter_total` | By `sink`. Deliveries a sink parked, because the receiver refused the event or a failure outlived its retries. Parked events are kept for a replay, a recorded prompt or reply until `governance.captureRetention` ends. |
| `straza_sink_duplicates_total` | By `sink`. Deliveries the receiver answered with 409, which means it already held the event. |
| `straza_sink_replayed_total` | By `sink`. Parked events that an operator's replay delivered and took off the parked list. |
| `straza_http_requests_total` | By `route` and `status`. Every answered request on both listeners. `/healthz`, `/readyz` and `/metrics` are left out, and so are the approver listener's 429 for its per-address rate and its 404 for a path it does not serve. |
| `straza_http_request_seconds` | By `route`. How long those requests took. A streamed answer counts when the stream ends. |
| `straza_http_errors_total` | By `route` and `status`. Server-side failures: answers of 500 and above, recovered panics, and internal JSON-RPC errors on `/mcp`, whose status reads `rpc` and the code. Answers in the 400 range are the caller's mistake and do not count. |
| `straza_memory_budget_bytes` | Bytes of memory that requests in flight on the MCP gateway, /v1/decide, the drafts routes and the import of an OpenAPI file may hold together: half of Go's memory limit, or 214748364 bytes, which the log writes as 204 MiB, when strazad has none. |
| `straza_memory_in_flight_bytes` | Bytes of memory charged now to the requests in flight on the MCP gateway and /v1/decide, by the bytes and the values of their bodies and at least 128 KiB each, and to drafts being read or checked, at 200 times their text, and to the import of an OpenAPI file at 74 times its body plus about 2 MiB for JSON, and at 37 times its body plus 40 MiB for YAML. A body counts twice its length while it is read, and a gateway call three times its body once it is allowed and while it waits for a person. A server's answer to a gateway call counts while it is read, or for a server that runs as a command or in a container once it reaches its call, until it is written to the agent, by its bytes and by the length JSON prints for it. |
| `straza_memory_refused_total` | Requests refused and answers dropped because the memory budget for requests in flight was full, by door: gateway for the MCP gateway, decide for /v1/decide, drafts for the drafts routes and `straza__draft_submit`, import for /v1/admin/apps/import/openapi, answer for a server's answer to a gateway call. A background check of a draft that waits for room is not counted. The caller was told to retry or to send less, and a refused gateway or decide request wrote no audit record. A dropped answer's call may have run, and its outcome record has `errorClass` `memory_full`. A Warn log line, at most once a minute, gives the refusals since the line before it. |
| `straza_transcript_store_bytes` | Bytes the recorded transcripts take. On Postgres it is the size of the transcript table, and on SQLite the size of the whole database file. |
| `straza_data_disk_free_bytes` | Free bytes on the filesystem that holds the data directory, or -1 when strazad cannot tell. |
| `straza_identity_provider_ready` | 1 when strazad has read the sign-in settings of the identity provider that `oidc.issuer` names, 0 while it cannot reach it. It stays 1 when the provider goes down later. The metric is absent without `oidc.issuer`. |

## Alert on what needs a person


Each row below is a condition worth an alert. For most of them a log line carries the cause, so read the log first.

| Alert when | What it means, and what you do |
|---|---|
| `straza_audit_lost_total` or `straza_audit_dropped_total` rises | The record of a decision, or the outcome record of a call to an MCP server, may be missing from the chain. Read the strazad log for `audit record lost`, for `audit record not confirmed`, whose record may still be on the chain, for `An audit record does not reach the audit log` or, under `block`, for `the outcome record of a gateway call could not be queued`, as [Doctor and logs]({{< relref "guides/operate/doctor-and-logs.md#read-the-server-log" >}}) explains, and look at the database. A record dropped under `drop-with-counter` leaves no log line. |
| `straza_audit_resent_total` rises | NATS lost audit records that it had confirmed, and strazad sent them again. The chain gets them, so look at NATS: its node lost power, its volume was replaced, or the audit stream was full, which `events.auditStreamMaxBytes` sets. When the count rises again without any of these, check that volume. Another reader of the bus, such as a sink, gets such a record late, or a second time when it had the record before NATS lost it. |
| `straza_audit_compared_age_seconds` is above 3600 | strazad has not caught up with the comparison for an hour. Either records still wait for NATS, or the audit log is behind. The chain gets its records late, and `events_outbox` grows. Read the warn line that starts `strazad has not been able to compare`, then check that NATS answers and the load on Postgres. After an upgrade of a large install the first comparison can take longer than an hour. |
| `straza_audit_refused_total` rises | A client's uploaded records were refused, and the client has deleted them. Search the audit log for `audit.refused`: each record names the uploader, the session and the reason. The warn line that starts `audit batch:` adds what to check. |
| `straza_outbox_records_lost_total` rises | An admin, identity, authentication or approval record is missing from the chain although its change stands. Read the error line that starts `outbox: a record could not be written after one retry`, `approval: the record could not be written after one retry`, `user revoke:` or `device revoke: the revoke committed but the device's sessions could not be listed`, which names the record, the user or the device, and look at the database. After a lost revocation event, the other replicas do not block the user until they restart. |
| `straza_gateway_replies_withheld_total` rises | An MCP server answered a call with the credential Straza injects for it, so the gateway withheld the reply. Find the critical `credentialEcho` verdict in Audit, which names the server and the tool, and fix or remove the server before you give it the credential again. |
| `straza_outbox_set_aside_total` rises | A record can never be published, so it is missing from the chain and the sinks. Read the error line `outbox row set aside`, which names the row's id, subject and size and the bus's `max_payload`. When `max_payload` is below 262144, raise it on the NATS server to its 1 MiB default, then run `UPDATE events_outbox SET attempts = 0 WHERE attempts = -1` so the relay publishes the rows it set aside. Otherwise read the row in `events_outbox` and report the line to the Straza project. |
| `straza_failclosed_total` rises | An internal failure turned a call into a deny. Find the error line `fail-closed: internal failure answered as a deny` and its `correlation_id`. |
| `straza_http_errors_total` rises | strazad answered a request with a server-side failure. Each count has one line in the log that names the route, a warning when the server or the agent caused it or the caller ended the request, and an error when Straza may be at fault. The server manager adds a warning of its own with the cause when a call that may have taken effect got no answer Straza could read before its time ran out or its request ended. It adds one too when an answer was larger than a REST tool's limit or than 16 MiB, and for a command or oci server it writes that one once for all the calls the answer ended. |
| `straza_approvals_unroutable_total` rises | An approval rule that names no approver role found no person behind the requester who can decide. Read the deny reason or the warn line `approval unroutable; denied at request`, then set the agent's sponsor to an active person in your identity manager, or add an approver role to the rule. |
| `straza_sink_deadletter_total` rises | A sink receiver refuses events or has been down past its retries. Run `strazactl sinks list`, fix the receiver, then `strazactl sinks replay <sink>`, as [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) shows. |
| `straza_sink_duplicates_total` grows steadily | The receiver is not removing duplicates by event id. Check the receiver's pipeline. One 409 after a redelivery is normal. |
| `straza_gateway_throttled_total` keeps climbing | An agent calls one MCP server in a tight loop, from one session or from many sessions of one user. Find the session and the user in the gateway's deny records, which name the rate. |
| `straza_memory_refused_total` rises for several minutes | strazad's memory budget for requests in flight stays full. Agents and clients are told to retry. A request charged above the whole budget runs only while no other request is in flight, and until then its caller reads that it needs more memory than the server has for one request. Read the warn line that starts `strazad refused requests` for the budget and the count, then raise strazad's memory limit, as [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) shows. When the line counts refusals for drafts and a draft is refused again, split it into smaller drafts. When it counts refusals for imports and a file is refused again, convert the file on your machine with `strazactl apps import --openapi`. When it counts answers of servers and an answer is dropped again, have the agent ask for a smaller page or use a filter, or raise strazad's memory limit. |
| `straza_transcript_store_bytes` passes `governance.transcriptBytesWatermark` | Recording is filling the disk. strazad also logs `transcript storage above watermark` every hour. Narrow the recording rule, shorten `governance.captureRetention`, grow the volume, or raise the watermark. |
| `straza_data_disk_free_bytes` runs low | The data directory's disk is filling. Free or grow the disk. In the enterprise profile the database disk belongs to Postgres, so watch it there too. |
| `straza_identity_provider_ready` is 0 for five minutes | strazad started while the identity provider was down and still has no answer from it, so nobody can sign in through it. Enrolled machines and agents with a key keep working. Read the warn line that starts `strazad cannot reach the identity provider`, or the error line `answers with a configuration strazad cannot use`, for the cause. |


These rules turn nine of the rows into Prometheus alerts. The windows and the disk threshold are examples, so set them to your own on-call habits. Two rules also match a new labelled series, whose first event `increase` misses.

```yaml
groups:
  - name: straza
    rules:
      - alert: StrazaAuditRecordsLost
        expr: increase(straza_audit_lost_total[10m]) > 0 or increase(straza_audit_dropped_total[10m]) > 0
        annotations:
          summary: strazad lost or dropped audit records. Read its log for "audit record".
      - alert: StrazaAuditRecordsResent
        expr: increase(straza_audit_resent_total[10m]) > 0
        annotations:
          summary: NATS lost audit records that it had confirmed, and strazad sent them again. Check the NATS node, its volume and whether the audit stream is full.
      - alert: StrazaAuditComparisonBehind
        expr: max(straza_audit_compared_age_seconds) > 3600
        annotations:
          summary: strazad has not compared its audit records with the audit log for over an hour. Check Postgres and NATS.
      - alert: StrazaOutboxRowSetAside
        expr: increase(straza_outbox_set_aside_total[10m]) > 0
        annotations:
          summary: A record can never be published. Read the strazad log for "outbox row set aside".
      - alert: StrazaFailClosed
        expr: increase(straza_failclosed_total[10m]) > 0 or (straza_failclosed_total unless straza_failclosed_total offset 10m)
        annotations:
          summary: An internal failure was answered as a deny. Find the error line by its correlation_id.
      - alert: StrazaSinkParked
        expr: increase(straza_sink_deadletter_total[15m]) > 0 or (straza_sink_deadletter_total unless straza_sink_deadletter_total offset 15m)
        annotations:
          summary: The sink {{ $labels.sink }} parked events. Fix the receiver, then replay them.
      - alert: StrazaMemoryBudgetFull
        expr: increase(straza_memory_refused_total[5m]) > 0
        for: 10m
        annotations:
          summary: strazad keeps refusing requests or dropping answers at {{ $labels.door }}, because its memory budget is full. Raise its memory limit.
      - alert: StrazaTranscriptsAboveWatermark
        expr: straza_transcript_store_bytes > 10737418240
        annotations:
          summary: Recorded transcripts are above 10 GiB.
      - alert: StrazaIdentityProviderAway
        expr: straza_identity_provider_ready == 0
        for: 5m
        annotations:
          summary: strazad cannot reach the identity provider, so nobody can sign in through it. Read the strazad log for the cause.
```

## Settings that move these numbers {.nostep}


A few settings decide when a counter moves, so read them together with your alerts. The [Configuration]({{< relref "reference/configuration.md" >}}) page lists every key.

| Setting | Default, and what it changes |
|---|---|
| `governance.auditBackpressure` | Default `drop-with-counter` on standalone, `block` on enterprise. Under `drop-with-counter` a database outage shows in the lost and dropped counters. Under `block`, decisions wait and then fail closed, which shows in `straza_failclosed_total`. |
| `governance.transcriptBytesWatermark` | Default 10 GiB. The size at which strazad starts logging the watermark warning. |
| `apps.catalog.warnSize` | Default 100. The catalog size that counts as oversize, and -1 turns the check off. |
| `governance.auditIngestBacklogLimit` | Default 50000. While this many records wait to be published, client uploads get 429 and retry. They show in `straza_http_requests_total` with the route `POST /v1/audit/batch` and the status `429`. |
| `governance.auditIngestPerSessionRPS` | Default 5. Uploads per second one session may make at one strazad, refused with 429 above it. |
| `events.auditStreamMaxAge` and `events.auditStreamMaxBytes` | Default 1440h, or twice `governance.captureRetention` when that is longer, and 2 GiB. How long and how much the audit stream keeps. A sink that stays down longer than that misses the records that aged out, so act on a sink with a growing backlog before then. Recorded prompts and replies leave the stream after `governance.captureRetention`. |
| `straza.limits.rps` in a server's manifest | 20 for a remote server and for a REST API server, and no limit on another runtime. The rate per session and server above which the gateway throttles. All sessions of one user together get five times that rate on the server. |


Patterns across many records, such as a burst of denies from one session, are the audit sentinel's job. It records its verdicts on the audit chain rather than as metrics, and it is off until you set `governance.sentinel.enabled`, as [The sentinel]({{< relref "guides/audit/sentinel.md" >}}) shows.
