---
title: The enterprise shape
description: Run strazad as identical replicas behind one load balancer, all sharing one database, one event bus and one key file.
summary: >-
  Under the enterprise profile strazad replicas keep no request state of their own, so any
  replica serves any session. They share one Postgres database, one NATS server with JetStream
  and one key file that seals stored credentials. A new server allows agents no local tool until
  a policy does, so the page adds a starter set.
pagetype: how-to
weight: 25
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: Alpine 3.20 container running one enterprise strazad from this page's config, with a local Postgres 16, a local NATS server with JetStream and the built-in issuer of a second, standalone strazad standing in for the identity provider, for the boot lines, /readyz, strazactl status, the refusal of a key that is not 32 bytes, the missing-issuer sentence, STRAZA_EVENTS_URL on its own and the auditBackpressure values. The kubectl commands, the load balancer, the several-replica claims and the database outage were not run, because this host has no cluster and the walk stayed at one replica, and the console sentence was not clicked. The break-glass warning and the two ways to set its password changed after the walk and were not walked. The section that gives agents their local tools was walked on 2026-11-01 on the enterprise demo stack at v1.0.0-1676-g9d9ad66e, with the same commands and PolicySet under scratch names and a token holding exactly identity:read, identity:write and policy:write. Every command printed the line this page quotes, and strazactl policy simulate for a subject holding only the application role allowed ls, a file read, a fetch, a subagent and the three approval tools, and denied rm -rf and a write to .env.local with the set's two reasons. A user who held the business role was denied rm -rf through the implication. The roles, the set and the assignment were removed afterwards, and no harness session ran under the set
  except: the kubectl commands, the load balancer, more than one replica, the database outage, the console sentence and the break-glass steps
  date: 2026-10-06
applies_to: enterprise
who: Operator
where: Shared config of every replica, and a terminal with kubectl or docker
steps: true
keywords: enterprise replicas postgres nats kek stateless
---


You run strazad as several identical replicas behind one load balancer, as the operator who has outgrown one host. You write one shared config for every replica and check the boot with kubectl or docker. At the end every replica answers ready through the load balancer, and the agents of your developers have their local tools.


In the enterprise profile a strazad process keeps no state of its own that a request depends on. Users, roles, policy, sessions, the signing keys and the audit chain live in one Postgres database. Every revocation, policy change and audit event travels over one NATS server with JetStream, the event bus, so any replica can serve any session. A replica that is killed can lose the newest audit records, which wait in its memory until they are written. When NATS loses audit records that it had confirmed, one replica finds them in Postgres and sends them again. The rate limits of an MCP server are an exception too, because each replica counts them in its own memory, so a session or a user can get a server's rate once for each replica. The one file every replica must hold is the key that seals stored credentials, and the cost of the shape is three moving parts to run and back up instead of one directory.


One thing a replica does keep is its own sessions with each remote MCP server, one for each MCP connection of a Straza session. No caller reaches the state a server keeps for another caller on any replica. A server that keeps state for each session sees one connection as two when its calls land on two replicas, so the state of one is missing on the other. If you run such a server, set the load balancer to keep each client address on one replica. Straza's clients keep no cookies, so affinity by cookie does not hold them.

## Point every replica at the same three things


Three settings make a set of processes one deployment:

| Setting | What it shares |
|---|---|
| `store.driver: postgres` with one `store.dsn` | The system of record, the same database for every replica. |
| `events.url` with `events.embedded: false` beside it | The NATS server, with the embedded bus turned off. `STRAZA_EVENTS_URL` alone does both. |
| `secrets.kekFile` | The 32-byte key that seals the signing keys and stored credentials, mounted from the same secret on every replica. A replica holding its own key cannot open the signing keys another one sealed, and refuses to start. |

The enterprise profile changes other defaults as well, such as refusing a person whom your identity manager has not provisioned first. [Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md" >}}) lists every difference with the setting that changes it.

```yaml
profile: enterprise
server:
  listen: 0.0.0.0:8420
  publicUrl: https://straza.example.com
  tls: { certFile: /etc/straza/tls/tls.crt, keyFile: /etc/straza/tls/tls.key }
store:
  driver: postgres
  dsn: postgres://straza:REPLACE_ME@db.internal:5432/straza?sslmode=require
events:
  embedded: false
  url: nats://nats.internal:4222
secrets:
  kekFile: /etc/straza/secret.key
oidc:
  issuer: https://idp.example.com/realms/prod
  clientId: straza
```


The repository compose file and the Helm chart set the same knobs through environment variables. Replace every host and path in the example with your own. Four values need care:

- `secrets.kekFile` names a file you make once, before the first boot, with `head -c 32 /dev/urandom > secret.key`. Mount it on every replica, and keep a copy apart from the database backups.
- `server.publicUrl` must be set in this profile, because its default `http://127.0.0.1:8420` is wrong for every client that is not on the host. It is the issuer inside every session token and must be the URL clients dial, so a load balancer in front means the load balancer's name here.
- Your own database password goes in the DSN.
- `oidc.issuer` names your identity provider, which people sign in through. strazad reads the provider's discovery document when it starts. When the provider is down, strazad starts anyway and asks again by itself, and nobody can sign in through the provider until it answers. Without `oidc.issuer`, their sign-in fails with `no login issuer configured`, and only the emergency break-glass administrator signs in, on its own local path.

## Watch one replica boot


Each replica's boot log names every shared part as it comes up. On the Helm chart, read one replica's log. With the repository compose file, `docker compose logs strazad` prints the same lines.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
kubectl -n straza logs deployment/straza-straza | grep -E 'store ready|external OIDC configured|event bus ready|strazad serving'
```
{{< /command >}}

{{< see >}}`store ready` with the driver `postgres`, `external OIDC configured` with your issuer, and `event bus ready` with `embedded` set to false, which means the replica joined the shared NATS server. The boot ends with `strazad serving`, the profile `enterprise` and your public URL.{{< /see >}}

[Doctor and logs]({{< relref "guides/operate/doctor-and-logs.md#read-the-server-log" >}}) shows these lines in full and explains each one.


Migrations run on every boot before `store ready` is logged, from the migration files embedded in the binary. The first boot on an empty database also creates the session and snapshot signing keys. Several replicas can start together on a new database or on a database that an earlier release migrated, and the store keeps one active key of each kind between them. One replica applies the migrations at a time. A replica that starts while another one migrates logs `another strazad is migrating this database, so this one waits for it` and goes on when that one is done.


They also create one break-glass admin between them, with no password, so no password reaches a log. Until it has one, the emergency sign-in refuses it, and every replica logs the warning `BREAK-GLASS: the emergency sign-in is closed` at each boot. Set its password in one of two ways.

An admin who signs in through your identity provider sets it on an admin API token with the scopes `identity:read` and `identity:write`, because strazactl looks the account up first. A new server has no such admin until you set `oidc.bootstrapAdmin` to your own username, start strazad and sign in, as [The first admin on enterprise]({{< relref "evaluate/identity-and-your-iga.md#the-first-admin-on-enterprise" >}}) shows. `read -rs` reads the password without showing it and keeps it out of the shell history. It still shows in the process list while strazactl runs, because it travels as a flag.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
read -rs BREAK_GLASS_PASSWORD
strazactl users set-password break-glass --password "$BREAK_GLASS_PASSWORD"
unset BREAK_GLASS_PASSWORD
```
{{< /command >}}

When no admin can sign in, for example because the identity provider signs nobody in, run `strazad break-glass set-password` in a strazad pod. It prints a new password once on your terminal and never into the pod's log. The pods start and run while the identity provider is down, so leave `oidc.issuer` in the release's values.

{{< command terminal="Terminal" purpose="kubectl against the cluster" >}}
```sh
kubectl -n straza exec deploy/straza-straza -- /usr/local/bin/strazad break-glass set-password --profile enterprise
```
{{< /command >}}

{{< see >}}`New break-glass password:` with the password, and a sentence that says it is shown only this once.{{< /see >}}

{{< now title="Store the break-glass password now" >}}Neither way shows it again. Every replica reads it at the next emergency sign-in, with no restart.{{< /now >}}

## Verify from the outside


Every replica answers `/readyz` with the store, the event bus, its audit relay and its audit chain. Ask through the load balancer, and let `strazactl status` ask the server that `STRAZA_SERVER` names. It needs no token.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
curl -s https://straza.example.com/readyz; echo
strazactl status
```
{{< /command >}}

{{< see >}}A ready replica answers `{"status":"ok","components":{"bus":"ok","chain":"ok","relay":"ok","store":"ok"}}`. `strazactl status` names the server, the strazad build with the profile `enterprise`, and `ok` for the bus, the chain, the relay, the store and the overall status.{{< /see >}}

When a replica's audit relay has failed for 30 seconds without getting an audit record through, its `/readyz` answers 503 with `relay` as `unavailable`, and a load balancer that checks `/readyz` sends it no calls until audit records flow again. `strazactl status` then ends with `strazactl: strazad is degraded, because its audit relay has failed for 30 seconds, so no new audit record reaches the chain. strazad's log names the cause on the lines that start with "relay: drain". Fix that and run strazactl status again`.

The audit chain has the same check. When the worker that writes the chain has failed for 30 seconds without writing a record, the replica's `/readyz` answers 503 with `chain` as `unavailable`. When the chain is the only part that fails, `strazactl status` ends with `strazactl: strazad is degraded, because its audit consumer has failed for 30 seconds, so no new audit record reaches the chain. strazad's log names the cause on the lines that start with "audit: append batch", "The audit consumer stopped" or "The audit consumer cannot start". Fix that and run strazactl status again`.


In the console, **Settings**, then **Configuration**, shows **Store** as `postgres` and **Event broker** as `external` on a replica that joined the shared bus. That page reads the running configuration and never edits it.

{{< shot name="demo-settings" caption="The demo stack's Configuration tab, where Store reads `postgres` and Event broker reads `external`." >}}


A replica that has never seen a session reads it from the database once, so a rolling restart behind the load balancer ends no session and asks nobody to log in again. During the upgrade from 2.3.0 to 2.4.0, a pod that still runs 2.3.0 can answer a session with a 401, because 2.3.0 does not read a session from the database. The client then checks in again with the same token. A kill switch pulled on one replica reaches the others over the event bus, which is why the bus is required above one replica and why the Helm chart refuses to render several replicas without it.

## Give agents their local tools


The first boot of an enterprise server creates the break-glass admin and the product roles, and no PolicySet. Its profile denies every local tool that no rule allows, so an agent on an enrolled machine runs no shell command, reads no file and calls none of the built-in approval tools until a policy allows them. This step adds a starter: an application role `local-tools` that a PolicySet matches, a business role `developer` that carries it, and the PolicySet `agent-guardrails`. Everyone who holds `developer`, a person or an AI agent, then gets the local tools, with destructive commands and secret-file writes denied.

Put an admin API token that holds `identity:read`, `identity:write` and `policy:write` in `STRAZA_API_TOKEN`, minted in the console as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows. Create the two roles, and let `developer` carry `local-tools`:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl roles create local-tools --kind application --description "Local tools of a developer's agents"
strazactl roles create developer --kind business --description "A developer and the agents that work for them"
strazactl roles implications add developer local-tools
```
{{< /command >}}

{{< see >}}`created role local-tools` and `created role developer`, each with its id, then `added: holding developer now also holds local-tools`.{{< /see >}}

Save the PolicySet as `agent-guardrails.yaml`:

```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: agent-guardrails
  description: Local tools and the built-in approval tools for every holder of local-tools
spec:
  match:
    roles: [local-tools]
  rules:
    - id: straza-approval-tools
      events: [tool.pre]
      tools: [mcp.call]
      apps: [straza]
      toolNames:
        allow: ["approval_request", "approval_status", "approval_await"]
      effect: allow
    - id: local-tools
      events: [tool.pre]
      tools: [shell.exec, file.read, file.write, file.edit, net.fetch, task.spawn]
      effect: allow
    - id: no-destructive-commands
      events: [tool.pre]
      tools: [shell.exec]
      command:
        denyPatterns:
          - "rm -rf *"
          - "git push --force*"
          # curl piped into a shell: sh, bash, zsh, dash, ksh or fish, also behind
          # sudo, env or a path. A pipe into grep, jq or shasum passes.
          - 're:(.*[;&|\n]\s*)?(sudo\s+)?curl\s.*\|\s*(sudo\s+(-\S+\s+(\w+\s+)?)*)?(env\s+(\S+=\S*\s+)*)?(\S*/)?(ba|z|da|k|fi)?sh([\s;&|)].*)?'
      effect: deny
      reason: "Straza: the agent guardrails deny recursive deletes, force pushes and a download piped into a shell. Run a narrower command, or ask an admin to change the agent-guardrails PolicySet."
    - id: protect-secrets
      events: [tool.pre]
      tools: [file.write, file.edit]
      paths:
        deny: ["**/.env*", "**/id_rsa*", "**/credentials.json"]
      effect: deny
      reason: "Straza: the agent guardrails deny writing secret files such as .env files, SSH keys and credentials.json. Ask a person to change the file, or ask an admin to change the agent-guardrails PolicySet."
```

The first rule lets an agent request, check and wait for its own approvals through the built-in `straza` app. No access row reaches that app, so only a rule opens its approval tools, and deciding is never one of its tools, so the rule gives no approver power. Its `whoami` tool needs no rule, because every session may call it until a rule denies it. The second rule gives back the local tools: shell commands, reading, writing and editing files, fetching URLs and starting subagents. Keep `file.read`, because it also covers the harness's search tools, such as Glob and Grep in Claude Code. The two deny rules hold whatever else allows, because a deny wins over every allow. The [PolicySet grammar]({{< relref "reference/policyset-grammar.md" >}}) lists every key, and a harness tool that Straza does not classify stays denied until you allow it by name, as [Harness tools by name]({{< relref "reference/policyset-grammar.md#harness-tools-by-name" >}}) shows.

Check the file, store it and make it live:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy validate -f agent-guardrails.yaml
strazactl policy apply -f agent-guardrails.yaml
strazactl policy activate agent-guardrails
```
{{< /command >}}

{{< see >}}`agent-guardrails.yaml: PolicySet "agent-guardrails" OK (4 rules, priority 0)` with a note that the server judges the roles the set names, then `applied agent-guardrails (Off, ...)` with its id, then `published agent-guardrails, it is live now; new snapshot` and the snapshot's id.{{< /see >}}


For a first test, give one person the role, here alice, whom your identity manager has provisioned:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl assign developer --user alice
```
{{< /command >}}

{{< see >}}`assigned developer to alice`{{< /see >}}

Then alice starts a harness session on her enrolled machine, as [Claude Code]({{< relref "guides/govern-an-agent/claude-code.md" >}}) shows, and its destructive command is denied with this set's reason. Once your identity manager assigns `developer`, assign it there instead, because the identity manager's next full write of that role's membership removes an assignment made with strazactl.

## When the database is down {.nostep}


Replicas keep deciding from memory while the database is down, and every server decision still leaves its audit record in an in-memory queue of 4,096 records. `/readyz` answers 503 on every replica. A load balancer that checks it can take them all out at once, as the Helm chart's readiness probe does. For calls that still arrive, what happens next depends on `governance.auditBackpressure`.

Under `block`, the enterprise default, no decision runs before its record is in the queue:

1. strazad keeps trying the oldest record until the database answers, and logs `audit queue waiting for the database` once.
2. The queue fills after 4,096 decisions, about 7 minutes at 10 decisions per second or 41 seconds at 100.
3. After that, each new decision waits up to 25 seconds for room and is refused with a reason that names the database. strazad logs one fail-closed line for each.
4. When the database is back, strazad writes the queue and logs `audit queue moving again`.

The queued records live in memory only, so a stop or a crash during the outage loses them.

To let replicas keep deciding through an outage and lose the records instead, set `governance.auditBackpressure: drop-with-counter`, the standalone default, in the configuration file. Your load balancer must then check `/healthz` instead of `/readyz`, which the Helm chart does not offer. strazad then tries each record four times over about 1.4 seconds, logs `audit record lost` with its type and id, and counts it in `straza_audit_lost_total`. Watch that counter and `straza_audit_dropped_total`, as [Metrics and alerts]({{< relref "guides/operate/metrics-and-alerts.md" >}}) shows. The setting has no environment variable, because it decides the enforcement posture.

## What is shared and what is not {.nostep}


| Shared through | What |
|---|---|
| The database | Users, roles and assignments, PolicySets and the compiled snapshot, sessions and revocations, the session and snapshot signing keys, approver devices and the hash-chained audit log. |
| The event bus | Audit events on their way to the chain and to sinks, revocations, policy activations, and the push lane that tells enrolled machines to stop. |
| A mounted file | The key-encryption key. |
| Nothing, local to a replica | Anything auto-minted into the data directory, which is a problem when it is not deliberate. |

The approver certificate and the WebPush key are the two local items that clients pin. In this shape you bring both as secrets, and the chart refuses to mint the approver pair for you. strazad mints the push relay token when its file is missing, so that token needs no backup. For the TLS choices of each listener, read [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md" >}}).


MCP servers are not part of a replica in this shape, except a REST API server, whose requests strazad makes itself. The enterprise profile refuses the `command` runtime, because a child process of strazad could read the key-encryption key and reach the database. Run each server as its own service or pod and add it as a `remote` server, the way the chart runs its demo server as a separate pod. [Deployment best practices]({{< relref "guides/operate/best-practices.md" >}}) has the network policy that lets only strazad reach such a pod.

## Undo {.nostep}


Scaling back to one replica needs no change beyond the replica count. Going back to the standalone profile is a migration of data you do yourself, because the SQLite store and the Postgres store are separate databases and nothing copies one into the other.
