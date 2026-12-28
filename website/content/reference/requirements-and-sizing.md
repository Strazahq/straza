---
title: Requirements and sizing
description: The processors, memory and disk each shape of Straza needs, what each number rests on, how the audit record grows, and the platforms and versions Straza was tested with.
pagetype: reference
weight: 4
draft: false
applies_to: both
keywords: requirements sizing hardware capacity cpu memory ram disk storage agents fleet audit growth platforms versions tested postgres nats kubernetes helm kind docker chromium
---


Pick the row that matches how you run Straza, then read what that row rests on. A row marked measured comes from a reading of a running system: a load run in a capped container for the standalone rows, and the running demo stack for the client and demo stack rows. A row marked chart default is a setting of the Helm chart, and a row marked estimate was derived from a run on another shape. [How the numbers were measured](#how-the-numbers-were-measured) gives the test setup and the command that repeats it.

## Choose a shape

| Shape | Who it is for | CPU | Memory | Disk | Basis |
|---|---|---|---|---|---|
| Standalone, one host, up to 100 connected agents | A solo operator or a small team | 1 core | 512 MB | About 60 MB for the `strazad` binary, and a data directory that starts near 2 MB and grows with the audit record | Measured |
| Standalone, one host, up to 1,000 connected agents | A team that runs every agent through Straza | 2 cores | 1 GB | The same | Measured |
| Enterprise, each strazad replica | An organization that runs the Helm chart | Request 100m, limit 1 | Request 128Mi, limit 512Mi | None, because Postgres and NATS hold the state | Chart default. Up to about 1,000 connected agents per replica is an estimate |
| Enterprise, the bundled Postgres | The same organization | Request 100m | Request 256Mi, limit 1Gi | 20Gi, then the audit growth below | Chart default |
| Enterprise, the bundled NATS | The same organization | Request 50m | Request 64Mi, limit 512Mi | 5Gi, of which the audit stream takes up to 2 GiB | Chart default |
| The client on each agent machine | Every workstation or host that runs a governed agent | Not measured yet | Not measured yet | About 30 to 33 MB for the `straza` binary, 64 MB for the one in the macOS package, plus the state directory of `straza service`, whose audit spool holds up to 32 MiB for each enrolled user while records wait to upload | The binary size is measured |
| The demo stack | Someone trying the whole product on one machine | 4 cores | 8 GB, with swap on | 20 GB free before the first boot, and the disk kept under 85 percent full | Measured at idle. The first boot was not measured |

## What each row rests on

### Standalone


Three runs of the load harness passed all of its checks. Each held its agents for 60 seconds in a container capped at the processors and memory shown, with swap off.

| Run | Peak memory of the container | CPU over the steady minute | CPU throttling |
|---|---|---|---|
| 100 agents in 1 CPU and 512 MB | 68 MiB | 14 percent of one core | Two periods during the start, 0.1 seconds in all |
| 100 agents in 2 CPUs and 1 GB | 68 MiB | 15 percent of one core | None |
| 1,000 agents in 2 CPUs and 1 GB | 326 MiB | 24 percent of one core | None |

The 1,000-agent run passed again when repeated with the command below. These latencies span both runs:

| Step | Time |
|---|---|
| A check-in | 124 to 133 ms at the 99th percentile |
| A governed MCP call through the gateway | 7 to 9 ms at the 99th percentile |
| An approved call resumes after the approval | Within 24 to 42 ms |
| 50 revocations reach their agents' push streams, none missed | Within 104 to 187 ms |
| One binding change reaches all 1,000 standing `/mcp` streams | 99 percent within 1.08 to 1.10 seconds, including the gateway's 1 second notification delay |

An idle standalone strazad holds about 50 MiB resident and uses 0.6 percent of one core. Its first boot on an empty data directory took 478 ms. After that boot and a burst of 45,000 requests, the directory held 1.6 MB.

The 512 MB row leaves seven times the 100-agent peak, and the 1 GB row three times the 1,000-agent peak. That room is for bursts of decisions, the SQLite page cache and more transcript capture than the runs used. The runs measured none of the three.

### Enterprise


The enterprise rows are the chart's defaults. With its demo agents connected, the demo stack's enterprise strazad holds 43 MiB and uses 0.8 percent of one core. Its Postgres holds 62 MiB and its NATS 15 MiB.

The 1,000-agent run peaked at 326 MiB, inside the chart's 512Mi limit, but it ran the standalone profile on SQLite. Two replicas on Postgres held 3,000 agents between them in a test run with no memory cap, so about 1,000 agents per replica under the default limit is an estimate. Above that, raise the memory limit or add replicas.

Calls are limited as well. A session gets 20 calls a second to a remote MCP server or a REST API server whose manifest sets no `limits.rps`, and all sessions of one user share five times that. Each replica counts these calls on its own.

strazad also needs memory during a database outage. Under `block`, the enterprise default of `governance.auditBackpressure`, a replica whose audit queue is full holds each new decision for up to 25 seconds before it refuses it. [The security model]({{< relref "security/security-model.md#audit-records-can-be-lost" >}}) gives the decision rate at which those held decisions reach the chart's memory limit.


At start strazad reads the memory limit of its container or systemd service and sets Go's memory limit to four fifths of it, about 410 MiB under the chart's 512Mi. The Go runtime then frees memory before the container reaches its limit. strazad logs one line with both numbers. Set the `GOMEMLIMIT` environment variable to choose another value. On a host with no memory limit strazad sets none.

Large audit records hold memory in strazad and in NATS for some seconds after they arrive, so each replica limits the bytes of audit records it passes to NATS in a second. That budget is one fiftieth of the Go limit, about 8 MiB under the chart's limit, and 8 MiB where there is no limit.

An ordinary record is about 1 KB, so ordinary load stays far below the budget: a run of 230,000 records in 45 seconds never reached it. Captured prompts and replies count too, at up to 64 KiB each. A client that uploads records of 200,000 bytes as fast as the upload route allows does reach it.

While a replica holds records back, audit uploads get `429`, and strazad logs `The relay is holding audit records back` at most once a minute. A straza client keeps the refused records in its spool and sends them again. In a test with three clients that uploaded 200,000-byte records, all 3,000 ordinary records of a fourth client reached the audit chain, half of them within 0.5 seconds and the last within 8.

If you run your own NATS, give it a memory limit and a `GOMEMLIMIT` of about four fifths of that limit. The bundled NATS runs with `GOMEMLIMIT=400MiB` under its 512Mi limit.

On NATS, `GOMEMLIMIT` was tested under the older limit of 256Mi, and the test was not repeated. Without it, three clients that uploaded 200,000-byte records got the NATS container killed for memory after 19 seconds. With `GOMEMLIMIT=200MiB`, NATS took 34 MB a second from a strazad under a 2 GiB limit for one minute.


Every NATS server of your own that holds the audit stream has to run version 2.14.4 or newer, or 2.12.14 or newer on the 2.12 line. An older one can run out of memory while strazad deletes old copies of recorded text. strazad logs a warning when it connects to one, as [Doctor and logs]({{< relref "guides/operate/doctor-and-logs.md#read-the-server-log" >}}) explains. It does not see the other servers of a cluster.

A replica opens up to 16 Postgres connections, or 4 for each processor that Go counts when that is more. Go counts processors by the container's CPU limit, rounded up, and at least 2 on a node that has them. Under the chart's limit of 1 a replica opens up to 16.

Postgres allows 100 connections unless you raise `max_connections`, and the bundled Postgres keeps that default. Six replicas come close to it. The chart's autoscaler, once you turn it on, allows 10 replicas by default, and those can open up to 160.


Keep the clocks of all replicas within a minute of each other, for example with NTP on every node. One replica at a time compares the audit records that strazad sent with the audit log, and leaves out the last two minutes by its own clock. When that clock runs more than a minute ahead of another replica's, the comparison can miss a record that the other one writes and NATS then loses.

The audit stream on NATS keeps a copy of each audit record for 60 days, and at most 2 GiB by default. It drops the oldest records first, so it fits the chart's 5Gi volume.

### Requests in flight


strazad keeps one memory budget for these requests while it works on them:

- calls at the MCP gateway
- `POST /v1/decide`
- the drafts routes that read and check a draft
- the import of an OpenAPI file

When many large requests arrive at once, the ones that do not fit in the budget are told to retry. The budget is half of Go's memory limit, which is two fifths of the memory limit of strazad's container or service:

| Memory limit | Budget |
|---|---|
| 512Mi, the chart's default | 204 MiB |
| 4Gi | About 1.6 GiB |
| None found, as for a binary on a host with no limit | 204 MiB, the budget of a 512 MiB pod |
| `GOMEMLIMIT` set | Half of `GOMEMLIMIT` |

The budget has no setting of its own. strazad logs it once at start, as [Doctor and logs]({{< relref "guides/operate/doctor-and-logs.md" >}}) shows.

At the gateway and at `POST /v1/decide`, strazad first charges a request by its `Content-Length`, before it reads the body. Once it has read the body, it charges by the body's bytes and the number of JSON values in it. In the table, b is the body's bytes, v its values and n the number of active policy sets that carry Rego.

| Route | While the body is read | Once it is read |
|---|---|---|
| MCP gateway | Twice `Content-Length`, or twice `server.mcpMaxBodyBytes` when the length is not given or is larger | `b*24 + v*350` |
| `POST /v1/decide` | Twice `Content-Length`, or twice `server.maxBodyBytes` when the length is not given or is larger | `b*12` |
| Either route, when n is 1 or more | Nothing more | Adds `b*(3+2n) + v*(700+200n)` |

Once a gateway call is allowed and its tool runs, or while it waits for a person's approval, its charge drops to three times its body. At every step a request is charged at least 128 KiB.

Under the chart's 512Mi with no Rego set, a 4 MiB call that carries a file's content as one string is charged 96 MiB, so two such calls fit at once. With one Rego set active, the same call is charged 116 MiB, and one fits.


A call that [sends a file]({{< relref "guides/serve-mcp-apps/send-a-file.md" >}}) is charged 2 MiB for its files, whatever their size, on top of the charge for the call itself. For each processor that Go counts, one replica passes on 16 such calls at once, and 50 MB a second over all of them. Under the chart's limit of 1, where Go counts 2, that makes 32 calls and 100 MB a second, so a file of 200 MB takes at least 2 seconds.

A call beyond that number is told to try again, and strazad logs a warning that starts `strazad refused a file, because all`, at most once a minute. If that line repeats, give strazad more processors or add replicas.

The 128 KiB floor comes from a measurement: on a server with a 512 MiB memory limit, a small call that waited on a slow tool held 80 to 128 KB. The budget divided by 128 KiB is therefore the most requests a pod can have in flight at once: about 1,600 under 512Mi and about 13,000 under 4Gi. A call keeps its charge until its tool answers, so slow tools need more memory for the same number of agents.

A request whose charge is above the whole budget is charged as the whole budget. strazad runs it only when no other request is in flight, and until then its caller reads that the request needs more memory than the server has for one request. On a busy small pod that answer repeats until you raise the memory limit or the caller sends less data in one call.

The answer of a server is charged to its call too, for every kind of server, and an error is charged the same as a result. While the call waits for the server, it holds only its small charge. strazad charges the answer of a remote MCP server or a REST API server while it reads it. The answer of a server that runs as a command or in a container is charged once it reaches its call. The charge lasts until the answer is written to the agent.

When an answer raised its call's charge, the agent has a time limit to read it: 30 seconds plus one second for each 64 KiB that the answer takes once printed as JSON. An answer that prints as 16 MiB gets 4 minutes and 46 seconds. After that strazad closes the connection and frees the memory.

An answer costs 2.4 times its bytes, plus a multiple of its length once printed as JSON: 18 times when the server has a credential that strazad scans the answer for, and 9 times when it has none. An answer of many small values can cost more, because each value takes memory of its own once strazad has read it: 48 bytes for each entry of a list, 190 for each list, 280 for each object and 60 for each key, on top of 8 times the printed length with a credential and 5 times without one. strazad charges the larger of the two. While strazad reads the answer of a remote MCP server or a REST API server, it charges that cost as if the answer were plain text, which prints at its own length. It charges at most 256 KiB ahead of the bytes read so far, and the first 4 KiB of each message are read without a charge. Text with many quotes, backslashes, control characters or the characters `<`, `>` and `&` prints longer than its bytes, up to six times as long.

Under the chart's 512Mi, one answer of ordinary JSON fits up to about 9 MiB from a server with a credential, and up to about 16 MiB from a server without one. A 16 MiB answer from a server with a credential needs a pod of about 1 GiB. An answer that holds almost only single digits fits up to about 7 MiB from a server without a credential.

When the budget has no room for an answer, strazad drops it, and the agent reads that its call may have run. An answer that costs more than the whole budget is dropped too, and the agent reads that it should ask for less data in one call. Either way strazad frees the answer's charge at once, and the call's outcome record has `outcome` `error` and `errorClass` `memory_full`.

If strazad drops the answer of a remote MCP server partway through reading it, it also closes that agent session's connection to the server. The same session's other calls in flight on that server then end with no answer, and the agent reads that they may have run. If strazad drops the answer after it has read it whole, the session stays open.

A draft is charged 200 times its text, and at least 128 KiB, while strazad reads and checks it. Under the chart's 512Mi, a draft of 500 KiB is charged about 98 MiB, so two fit at once. This charge applies to:

- `POST /v1/admin/drafts`, which creates a draft or adds to your working draft, and which charges the text the draft already holds with the text you send
- `POST /v1/admin/drafts/check` and `PUT /v1/admin/drafts/{id}`
- reading an open draft, which checks it again, and rebasing or undoing a draft
- the objects draft of an installed server
- an agent's `straza__draft_submit`
- each pass of the server's background check of drafts

A refused drafts route answers `429` with `Retry-After: 2` and `Straza: this draft request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds, or split the draft into smaller drafts.`

For a draft charged above the whole budget the sentence is `Straza: this draft request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Split the draft into smaller drafts, or ask an admin to raise the server's memory limit.`

A background check that does not fit waits for the checker's next round.

An OpenAPI file sent to `POST /v1/admin/apps/import/openapi` is charged while strazad converts it: 74 times its body plus about 2 MiB for JSON, and 37 times its body plus 40 MiB for YAML. Under the chart's 512Mi, one import of a 1 MiB JSON file is charged 76 MiB and one of a 1 MiB YAML file 77 MiB.

The budget does not count:

- publishing a draft or a direct change such as a policy apply, so an admin can still change policy while agents fill the budget
- a manifest file in the watched directory
- audit uploads
- the tool lists and views that strazad reads outside a call
- an answer of a server that runs as a command or in a container before it reaches its call, up to 16 MiB for a message

A refused gateway or decide request writes no audit record, because nothing was decided. A dropped answer belongs to a call that was sent, so that call has the outcome record described above.

[What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) gives the sentences the caller reads, and [Metrics and alerts]({{< relref "guides/operate/metrics-and-alerts.md" >}}) gives the three metrics that show how full the budget is and how often it refused a request.

### A proxy in front of strazad


An ingress or a load balancer in front of strazad needs these settings when a tool sends files:

| Setting | Needed | Default of the NGINX ingress | Default of Traefik |
|---|---|---|---|
| Size of a request body | Above the largest call with all its files, and a call takes up to 10 | 1 MB | No limit |
| Buffering of the request | Off | On | Off |
| Time to receive a request | As long as the slowest upload | 60 seconds between two reads, and none for the whole | 60 seconds for the whole request |

The proxy's time to wait for an answer must be longer than the 120 seconds that a held call keeps its connection open. [Kubernetes with Helm]({{< relref "guides/operate/kubernetes-with-helm.md#an-ingress-for-files" >}}) has the settings by name.

### The client


`straza service`, the Straza background service, runs for as long as the machine governs agents and holds every session of the machine. Its memory and CPU have not been measured yet.

A hook is a short process that starts for each tool call, asks the service for the decision over a local socket, or a named pipe on Windows, and exits. The load harness holds it to a budget of 25 ms from start to exit at the 95th percentile on Linux, which this page did not measure.

On a Mac, the release's `straza` needs macOS 12 or later, the floor that its Go toolchain writes into the binary. The Managed Login Items profile that keeps the service switched on, which the Jamf Pro and Intune recipes install, needs macOS 13 or later.

### The demo stack


Fifteen containers ran on about 4.4 GiB of memory at idle, counting resident and swapped memory. These took most of it:

| Containers | Memory at idle |
|---|---|
| Elasticsearch and Kibana | 1.8 GiB |
| midPoint with its Postgres | 1.6 GiB |
| Keycloak | 0.65 GiB |
| strazad with its Postgres and NATS | 120 MiB |

At their peaks, the containers summed to 5.6 GiB. The host also ran other services and held 3.6 GiB in swap, which is why the row asks for swap on an 8 GB machine.

The images take about 10.8 GB and the volumes about 0.2 GB after the seed. Elasticsearch stops placing new indices on a disk that is more than 85 percent full, so the row keeps the disk below that. The 20 GB is an estimate: those 11 GB, plus room for the index and the logs to grow while the disk stays under 85 percent full.

## How the numbers were measured


The standalone rows come from the load harness in the repository's `test/load` directory. It boots a real standalone strazad, with SQLite and the embedded NATS, and drives real agent sessions against it from the same process. Each agent checks in, holds a push stream and a standing `/mcp` stream open, and checks in again every 30 seconds. One agent in ten sends a recorded conversation turn every 20 seconds. While the agents stand, the harness calls the gateway, revokes sessions, approves held calls and changes a binding, and it times each step against a budget.

Because the agents share the process with strazad, every memory and CPU number from these runs is an upper bound for strazad and its agents together.

The runs used the harness built from source with Go 1.26.6 on 2026-10-07, in an Alpine 3.20 container with swap off. The host had 4 cores and 7.3 GiB of memory, and ran Rocky Linux 10.1, Docker Engine 29.4.0 and the demo stack at the same time. Memory is the peak that the container's control group charged, and CPU is the container's use over the steady minute. The command below repeats the 1,000-agent run.

{{< command terminal="Terminal" purpose="in a clone of the repository" >}}
```sh
mkdir -p /tmp/sizing
CGO_ENABLED=0 GOOS=linux go build -o /tmp/sizing/loadrig ./test/load
docker run --rm --cpus 2 --memory 1g --memory-swap 1g --user "$(id -u):$(id -g)" \
  -v /tmp/sizing:/w -w /w alpine:3.20 \
  ./loadrig -only fleet -fleet 1000 -fleet-duration 60s -fleet-capture-pct 10
```
{{< /command >}}

{{< see >}}The last line reads `report: perf-report.json (pass=true)`, and `perf-report.md` in `/tmp/sizing` holds one row for each probe.{{< /see >}}

## How the audit record grows


Decisions, approvals, sign-ins and admin changes write audit records, and [Events and the audit record]({{< relref "reference/events.md" >}}) lists each kind. A stored record takes about 0.9 KB with its index on SQLite. On the demo stack's Postgres, a tool decision averaged 741 bytes and an MCP decision 911 bytes before the index, so plan on about 1 KB. The audit chain keeps every record, and no setting deletes old ones, so it grows for the life of the deployment.

The other copies and the recordings have a time limit:

| Data | Size | Kept for |
|---|---|---|
| The copy of each record on the audit stream | About 0.9 KB | `events.auditStreamMaxAge`, 60 days by default, and up to `events.auditStreamMaxBytes`, 2 GiB by default |
| A published record in the outbox table | One copy of the record | `governance.outboxBulkRetention`, 48 hours by default, and longer while strazad has not found the record in the audit log |
| A recorded conversation turn, and its copy on the audit stream | As large as its prompt and reply | `governance.captureRetention`, 30 days by default |
| A row for each tool call of every session, once a policy records anything | About 160 bytes with its indexes | `governance.captureRetention` |
| A row for each conversation, once a policy records anything | About 1.1 KB | `governance.captureRetention` |

When strazad runs its embedded NATS, the audit stream sits in the data directory. Otherwise it sits on the NATS server's volume.

To size the database, multiply the audit records a day by 1 KB. An agent that makes 5 decisions a minute around the clock writes 7,200 records a day, about 7.2 MB. Ten such agents write about 72 MB a day, about 2.2 GB a month.

## Tested with


This table records what the docs and the tests ran on, and it makes no promise of support for each version. `straza service` runs on Linux, macOS and Windows. On Windows an administrator installs the service from the Straza MSI, as [Install]({{< relref "guides/operate/install.md#install-the-service-on-windows" >}}) shows. On macOS an administrator installs it from the Straza package for macOS, as [Install]({{< relref "guides/operate/install.md#install-the-service-on-macos" >}}) shows. Releases from 2.0.0 carry that package signed and notarized, and you can also build it on a Mac from the source tree.

The MSI and package rows below say what ran. Other macOS rows were run before the service reached macOS, and the Windows rows other than the service and MSI rows before it reached Windows.

| Component | Version | How it was tested |
|---|---|---|
| `strazad`, `strazactl` and `straza` on Linux amd64 | Rocky Linux 10.1 and Alpine 3.20 | The install walk ran in an Alpine 3.20 container on 2026-10-06, and the runs on this page on a Rocky Linux 10.1 host on 2026-10-07. |
| `strazad` and `straza` on Linux arm64 | Alpine 3.20 | A server start, an enrollment and hook calls ran in a container on 2026-12-23. |
| The `straza` deb and rpm packages on Linux amd64 | Ubuntu 22.04, 24.04 and 26.04, Debian 12 and 13, UBI 9 and 10, Rocky Linux 9 and 10 | Installed, upgraded with 15 open sessions and removed on 2026-10-21 in containers with systemd as PID 1, each against a standalone strazad. The containers ran on one host's 6.12 kernel, so the distributions' own kernels were not run. |
| The Go test suite on Windows amd64 | Windows with Go 1.26.6 | The full suite passed natively on 2026-09-22, and the three binaries were built in release shape on 2026-10-07. |
| `straza service` on Windows amd64 | Windows 10, not enrolled in Intune | On 2026-10-22 the service ran under its own OS account, a person enrolled and ran a Claude Code session through it, 30 sessions started in two bursts of 15 around a restart, and it was upgraded while a session was open. It was installed with the commands of that version, before the MSI existed. Windows 11, Intune and App Control were not run. |
| The Straza MSI on Windows amd64 | Windows 10 | MSIs built from the source tree at v1.0.0-1600-g3c02a286 were installed, upgraded while hooks ran, refused as a downgrade, uninstalled and purged on 2026-10-26 by a test script. |
| The Straza package for macOS | macOS 26.6.2 | A test script installed, upgraded, uninstalled and purged an unsigned package built at v1.0.0-1610-g366fac50 in a virtual machine on 2026-10-26. On 2026-10-27 it did the same with a package built at v1.0.0-1615-g272946e5, signed with the Developer ID and notarized by Apple, which spctl accepted as Notarized Developer ID on the Mac that built it. |
| The Go test suite and `straza` on macOS | One Apple silicon Mac with Docker Desktop 29.7.2 | The commit checks, which run the suite, passed on 2026-10-01, and `straza` served Claude Desktop the same day. |
| The other release builds | macOS amd64, Windows arm64 | Built in release shape with `CGO_ENABLED=0` on 2026-10-07, and not run. |
| The container image | linux/amd64 and linux/arm64 | Built from `deploy/Dockerfile` and run as the demo stack's strazad. The published linux/arm64 image ran on kind. |
| Go, for a build from source | 1.26.12 | `go.mod` requires Go 1.26 and names go1.26.12 as its toolchain, which the go command fetches when the installed one is older. The load runs on this page used 1.26.6. |
| PostgreSQL | 16.13 | The demo stack's database for the enterprise profile. The chart's bundled Postgres uses the `postgres:16` image. |
| NATS | 2.15.4 as a server of its own, 2.14.7 inside strazad | The demo stack's event bus and the chart's bundled NATS use the `nats:2.15.4` image. strazad embeds 2.14.7, which the standalone profile and the Go test suite run on. |
| Keycloak | 26.8.2 | The demo stack's OIDC login provider. |
| midPoint | 4.10.5 | The demo stack's IGA tool, connected over SCIM. |
| Elasticsearch and Kibana | 8.14.3 | The demo stack's SIEM overlay. |
| Docker Engine and Docker Compose | Engine 29.4.0, Compose 5.1.3 | The demo stack and the runs on this page. |
| kind, kubectl and Kubernetes | kind 0.33.0, kubectl 1.37.0, node image v1.37.0 | The chart walks on kind clusters from 2026-09-19 to 2026-12-14. |
| Helm | 3.16.4 and 4.2.4 | 3.16.4 installed the chart in the first kind walk, and rendered chart 2.0.0 on 2026-11-01. 4.2.4 installed and rolled back the chart on kind on 2026-11-23, and rendered chart 2.5.0 on 2026-12-14. |
| Chromium | 151.0.7922.34, the headless shell, driven by Playwright 1.62.1 | The console walks. |

## What these numbers leave out


- The agents ran in the same process as strazad, so the server's own share of memory and CPU was not separated. That needs the harness on a second machine.
- Postgres ran in none of the capped containers, so the enterprise numbers per replica rest on the chart defaults and the standalone runs.
- No run held more than 1,000 agents in a capped container.
- A server on arm64, on macOS or on Windows was not measured for this page.
- The first boot of the demo stack was not timed or measured.
