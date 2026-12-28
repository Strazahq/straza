---
title: Audit and evidence
description: What each audit record holds, how the hash chain shows an edit or a removal, how records reach your SIEM, and what an auditor can prove with them.
pagetype: explanation
weight: 100
draft: false
summary: >-
  Straza writes an audit record for every decision. The record names who acted, what was asked, which rule decided and under which policy. Each record carries the hash of the one before it, so an edited record or a gap breaks the chain. A sink copies the records to your SIEM, and that copy exposes a rewritten chain.
noun: audit
keywords: audit evidence record hash chain sink siem verify snapshot transcript sentinel auditor
---


Every decision Straza makes about what an [agent]({{< relref "concepts/identities.md" >}}) may do leaves an audit record. Straza records allows as well as denies, because a missing decision would look the same as an allowed one. Each step a [person]({{< relref "concepts/identities.md" >}}) took on an [approval]({{< relref "concepts/approvals-model.md" >}}) is recorded too. The records form a hash chain, so you can check later that none was edited or removed from the middle. A sink copies them to a system you control, such as your SIEM.

## What a record holds


An auditor can answer these questions about a decision from its record alone:

| The question | What the record holds |
|---|---|
| Who acted | The user, the session and the coding tool or MCP client it came from |
| What was asked | The tool and the command, or the MCP server, its tool and the arguments |
| What was decided | The effect and the reason the agent read |
| By which rule | The rule's id and the name of the [policy]({{< relref "concepts/policy-model.md" >}}) set it belongs to |
| Under which policy | The id of the signed snapshot the decision was made under |

The record of a harness tool also carries the tool's input, cut at 8 KiB, such as the file text of a write or the prompt of a spawned agent. For a tool that Straza classifies, it also keeps the harness's own name, such as `Skill` behind a file read. The end of this page lists the exceptions.

The snapshot id names the exact policy state that governed the decision, even after the policy text changes. When a default decided, the rule and the set are left empty. On a server with pinned [objects]({{< relref "concepts/objects.md" >}}), a gateway record also names the object, such as the database sales_eu on postgres.


Besides tool decisions, the chain records:

- every admin change, with the person or token that made it and the credential it came through, so a leaked token shows as the token that acted,
- sign-ins, refused sign-ins and session ends,
- the kill switch and its lift,
- each phase of an approval, with its decider,
- every [draft]({{< relref "concepts/drafts.md" >}}), from its creation to its publish or discard.

[Events and the audit record]({{< relref "reference/events.md" >}}) lists every type and field.

## How a record reaches the chain


The Straza service on the agent's [machine]({{< relref "concepts/machines-and-sessions.md" >}}) writes its decisions to a local spool and uploads them in batches. The Straza server, strazad, files each record under the signed-in user. A client can send only tool decisions and recorded conversation turns, so it can never write an admin or sign-in record. strazad's own decisions go to a queue in memory, then to a durable outbox in its database, then through its event bus into the chain. A record can therefore appear a moment after its step.

Records are written after the decision, so in normal operation a tool call never waits for its record. Operators would turn off a log that slowed every command. The cost is a short window in which a record can be lost:

- If strazad crashes, the records still in memory are lost.
- A full or unwritable spool on the machine loses records.
- When strazad's queue is full, the standalone profile drops new records and counts the loss.

On a full queue, the enterprise profile makes new decisions wait for room and then refuses them, so no decision runs before its record is in the queue.

## The hash chain


Each record stores the hash of the record before it, and its own hash covers that link and its own bytes. Changing a record, or removing one from the middle, breaks the chain at that point. A verify run walks the records in order and names the first record where the chain broke.

Over TLS or on localhost, [the console]({{< relref "guides/console/overview-and-audit.md" >}}) also checks the chain in your browser: the Overview re-hashes the 25 newest records, and the Audit screen every record it has loaded, starting with the newest 200.


The chain alone misses two kinds of tampering. Someone who removes only the newest records leaves a shorter chain that still verifies. Someone who owns the database can change a record and rewrite every later one, and that chain verifies too. The copy in your SIEM exposes both, because the chain no longer matches it.

## Delivery to your SIEM


Sinks forward records to another system. A webhook sink sends each record, or a batch, as an HTTP request, and signs it when you give it a secret. A file sink appends records and syncs the file before it counts them as delivered.

Delivery is at least once, so a receiver must drop duplicates by the record's id. An outage delays delivery while the event bus holds the records, by default 60 days or 2 GiB, whichever comes first. A receiver that is away longer misses the oldest ones. A delivery the receiver refuses is parked and can be replayed. Watch delivery failures, because a sink alone does not prove that every record arrived.

A sink with no filter receives every record except conversation text, and a tool record can hold file text or a subagent's prompt. Sending transcripts needs an explicit setting in that sink. [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) covers the setup.

## What an auditor can prove


With the chain and a copy in your SIEM, an auditor can show:

- that a given call was decided, by which rule, under which exact policy, and what the agent was told,
- who approved a held call, where they decided it, and which enrolled device signed a person's own decision,
- who published each change to servers, roles and policy, and which access-widening lines they confirmed,
- that no record was changed or removed since your SIEM received it.

An action that never reached Straza, such as a command on a machine without the hook, leaves no record, as [the security model]({{< relref "evaluate/security-model.md" >}}) sets out. A signed decision proves which device decided, but not that the person acted. [Compliance mapping]({{< relref "security/compliance.md" >}}) shows which NIS2 measures and ISO/IEC 27001 controls these records supply evidence for.

## Conversations and the sentinel


Straza records the text of a conversation only when a policy set that matches the session turns recording on. [Record a conversation]({{< relref "guides/write-policy/capture.md" >}}) shows how to turn it on. The person sees a line at session start that says so. Gemini tells only the agent, and a run without a screen, such as `claude -p`, shows no line. A session that was already running shows none until its next start.

The chain keeps only each turn's hash and size. The text goes to a separate store that deletes it after 30 days by default. Tool input is not conversation text, so the audit record keeps it even with recording off.


The audit sentinel reads the records after the fact, judges whole sessions, for example one with a burst of denies, and writes its verdicts to the same chain. It is off by default and never blocks or revokes anything. When it fails, it fails open and raises an alarm, as [The sentinel]({{< relref "guides/audit/sentinel.md" >}}) explains.

{{< details summary="What an expert needs here" >}}

A record's own hash is the SHA-256 of the previous record's hash, a newline and the record's bytes. The bytes are stored as text and never re-rendered, because a reformatted record would no longer match its hash. Names the admin API adds for display, such as the username behind a user id, are kept outside the hashed bytes, so they never invalidate a record.


Each record is at most 256 KiB. A longer one keeps a prefix of its longest strings, each followed by its whole length and SHA-256, so you can hash your own copy of a huge command and compare. When cutting cannot make it fit, the record keeps who acted, the decision and the command, and names the size and hash of the whole record.

Gateway records keep the call's arguments up to 8 KiB, with a marker when cut. They leave out the justification of a held call and the query of an upload address, and keep only the digest and size of a submitted draft. The tool record of a call through the gateway holds no arguments, because the gateway's record has them.


The service removes a batch from its spool once strazad has accepted it. Event ids let strazad drop a retried duplicate. strazad files an uploaded event of any type but a conversation turn as a tool decision.

An uploaded record that names no session takes the uploader's session. One that names an earlier session of the same user on the same device keeps it. strazad refuses a record that names a session of another user or device, an unknown session, or a value that is not a session id. It logs one warning line with the count for each such session, and `straza_audit_refused_total` counts each record. Refused records stay out of the chain, and the client deletes them.

[Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md#backpressure" >}}) shows how each profile handles a full queue.


Once a record is committed to the outbox, a relay publishes it to the event bus, NATS JetStream, and a consumer appends it to the chain. The relay sends control events such as revocations ahead of audit traffic.

The event bus can lose a record that it had confirmed, for example in a power failure, so strazad compares the outbox with the chain every five minutes and sends a missing record again. It lands at the end of the chain with its original time, so it can come after younger ones.


On enterprise, when strazad cannot queue a record because its database is down, it refuses the decision with a reason that starts `Straza: this action did not run, because its audit record could not be written`.


Prompts and replies are hashed in full before any redaction or size cap, so the chain holds the hash of text it did not store. When matched sets disagree on redaction, the set that redacts applies. On enterprise the text can live in an object store you configure instead.

A search for a leaked secret sends only the hash of the value, and finds only a prompt or reply whose whole text is that value.

![Diagram: the recording pipeline from a governed session through the policy gate, hashing, redaction and the spool to the chain and the transcripts screen](../../static/diagrams/capture-pipeline.png)
{{< /details >}}

{{< next "guides/set-up-straza-for-a-team.md" >}}
