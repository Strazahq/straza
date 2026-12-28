---
title: Record a conversation
description: One role's conversations are recorded with secrets masked, and you have read a recorded prompt back.
summary: >-
  Recording is a policy decision: a policy set that matches a role and carries a `capture` block
  records that role's prompts and replies. The person sees at session start that
  recording is on, except in Gemini, which tells only the agent, and in runs without a screen. In `redact` mode, credential shapes are masked before anything leaves
  the machine.
pagetype: how-to
weight: 50
draft: false
tested:
  version: v1.1.0
  platform: Linux, against the enterprise demo stack under the enterprise profile, with strazactl logged in as an administrator and the hook events fed to straza hook by hand in a Linux container enrolled as dana
  date: 2026-09-28
applies_to: both
keywords: capture verbatim redact transcript
who: Admin
where: Console or strazactl, and the agent's machine
steps: true
modes: [console, cli]
mode_default: console
---


Recording is a policy decision about whose conversations are kept. A policy set that matches a role and carries a `capture` block turns recording on for that role's sessions: the prompts as they are submitted, and each reply when its turn ends. The person sees one line at session start that says so. Gemini shows no such line, so there only the agent is told. A run without a screen, such as `claude -p` or `codex exec`, shows none either. A session that already runs when you turn recording on is recorded once its machine holds the new policy, and it shows no line until its next start. So tell the people of the role before you publish. In `redact` mode, credential shapes are masked before anything leaves the machine, and when two sets disagree, redact wins.

## Before you start {.nostep}


- The `local-tools` allow rule from [Your first deny]({{< relref "guides/write-policy/first-deny.md" >}}) live for your role.
- An administrator's console sign-in, or an admin API token for `strazactl` in `STRAZA_API_TOKEN` minted in the console as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows.
- An enrolled machine held by a user of the role, here `dana`.

## Turn recording on


{{< console >}}
Recording is a property of a policy, never a wizard outcome, so open a live policy that matches the role:

{{< clicks "Policies" "local-tools-guardrails" "Change" "Secrets masked" "Apply" "Save and publish" "Publish" >}}

{{< shot name="policy-recording" caption="The **Change recording** sheet with **Secrets masked** picked." >}}

**Change** sits under the fact Recording on the policy's page. The sheet `Change recording` offers `No recording`, `Word for word` and `Secrets masked`. Once published, the policy's row on Policies carries the mark `REC`.
{{< /console >}}


{{< cli >}}
Save this as `session-recording.yaml`. A policy set needs at least one rule, so the capture block sits beside the `local-tools` allow rule.

```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: session-recording
  description: Record the prompts and replies of every local-tools session, with credentials masked
spec:
  match:
    roles: [local-tools]
  capture:
    conversations: true
    mode: redact
  rules:
    - id: local-tools
      # A policy set needs at least one rule, so the capture block sits
      # beside the local-tools allow rule.
      events: [tool.pre]
      tools: [shell.exec, file.read, file.write, file.edit]
      effect: allow
```

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy apply -f session-recording.yaml
strazactl policy activate session-recording
```
{{< /command >}}

```text
applied session-recording (Off, 01a0e997-1b2e-71ff-af39-06dc4238e28e)
published session-recording, it is live now; new snapshot 4adaae7033b474860dce4538a502280e72a95d0b67375de95d3a307807e05cab
```
{{< /cli >}}

`conversations: true` turns recording on, and `mode: redact` masks recognizable credential shapes: AWS access key ids, every kind of GitHub token, bearer values, complete PEM blocks, Straza tokens and address signatures. The battery is deliberately narrow, because a false positive destroys the text it scrubs. A `mode` without `conversations: true` is rejected as inert.

## Submit a prompt


{{< only form="cli" >}}The session runs on dana's enrolled machine.{{< /only >}}

The next session start shows the person the recording notice:

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"SessionStart","session_id":"a7d5f2b4-6ea2-4b8b-9f30-5c1e4a6b8d07","cwd":"/home/dana/work","source":"startup"}' | straza hook --harness claude-code
```
{{< /command >}}

```text
{"hookSpecificOutput":{"additionalContext":"When Straza denies a tool call, tell the user, follow the reason it gives, and do not work around it.","hookEventName":"SessionStart"},"systemMessage":"🛡 Straza active: dana @ localhost:8420 · conversations recorded with secrets masked"}
```

The one-line `systemMessage` for the person ends with the notice. Under `mode: verbatim` it says `word for word` in place of `with secrets masked`.


Claude Code sends the prompt text in its `UserPromptSubmit` event. The hook hands it to `straza service`, which hashes the full original, masks it, caps it at 64 KiB and spools it to the audit pipeline. Because the event is observational, the hook answers with silence and exit code 0.

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"UserPromptSubmit","session_id":"a7d5f2b4-6ea2-4b8b-9f30-5c1e4a6b8d07","cwd":"/home/dana/work","prompt":"Deploy the billing service to staging. Use the key AKIAIOSFODNN7EXAMPLE for the S3 bucket."}' | straza hook --harness claude-code; echo "exit $?"
```
{{< /command >}}

{{< see >}}`exit 0`{{< /see >}}


The service starts an upload once the prompt is spooled, and another every 15 seconds, so the hook exits without waiting. When a turn ends in Claude Code or Codex, the hook reads the reply from the new lines of the transcript file and hands it to the service. Gemini CLI and the Python kit send it in the hook event.


## What a turn holds {.nostep}

A turn is one prompt and one reply. The reply holds what the agent wrote until the turn ended: the notes during the work, then the answer. For Claude Code and Codex, Straza also records where the answer begins, and the admin API returns that place as `answer_at`. A reply over 64 KiB then loses the end of its notes and keeps the answer. An answer that is over 64 KiB itself loses its end, and so does a long reply of any other harness.

What a recording holds of a subagent depends on the harness:

| Harness | Start of the answer | The subagent's task | The subagent's reply |
|---|---|---|---|
| Claude Code | Recorded | Recorded at its first stop | Its notes and the report it hands back |
| Codex | Recorded | Only from Codex's older subagent tools, because the newer ones do not send it | Its notes and its answer |
| Gemini CLI | Not known | Not recorded | Not recorded |
| Python kit | Not known | Not marked as a subagent's | Not marked as a subagent's |

In the Python kit, LangChain's callback handler records a subagent's task and reply like an ordinary prompt and reply. The hooks for the Claude Agent SDK, `straza_hooks()`, record as Claude Code does.

A subagent's turns belong to the session of the agent that started it and name the subagent's type. The admin API also returns `agent_id`, which tells two subagents of one type apart. A task is listed as a task and not as a prompt of the person.

The audit record of the call that started a subagent holds the task too, whatever the recording says, and there no secret is masked. [Events and the audit record]({{< relref "reference/events.md" >}}) describes it.

## Read it back


{{< console >}}
{{< clicks "Transcripts" >}}

{{< shot name="transcripts" caption="**Agents and people** with the recorded conversations of dana and mara. The buttons on the right show only what is live, was denied or needed approval." >}}

The page opens on **Agents and people**, the most denied calls first. Click a row to list its conversations, and click a conversation to open it. The second tab, **Conversations**, lists everybody's. **Last 7 days** and **Filter** narrow both lists.

{{< shot name="transcript-open" caption="An opened conversation: the prompt, one line for the tool calls, and the reply." >}}

An opened conversation shows each prompt, one line for its tool calls, and the reply. Click the line to see how each call was decided. Denied calls and those that needed approval show without a click. A subagent opens as a conversation of its own.

To find a text, type it into the search field of **Conversations**. To look for a secret, open **More** and pick **Find an exact value**. Your browser hashes it, so the secret never leaves your machine.
{{< /console >}}


{{< cli >}}
`straza status` on the machine names the Straza session id. The transcript shows the masked prompt, the mode it was recorded under, and a truncation marker with the full-content hash when the cap applied. A subagent's turns read `task (researcher)` and `reply (researcher)`.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl sessions transcript 01a0e997-1d3f-7542-b42f-c6b6eba5c031
```
{{< /command >}}

```text
session 01a0e997-1d3f-7542-b42f-c6b6eba5c031: dana, 1 turns

[19:56:29] prompt (redact)
Deploy the billing service to staging. Use the key [REDACTED] for the S3 bucket.
```

Across sessions, search by substring, and add `--user` when you know the user. The `--value` form hashes a secret locally and matches turns whose whole content equals it.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl transcripts search billing --user dana
```
{{< /command >}}

```table
TIME                 USER  SESSION                               KIND    CONTENT
2026-09-28 19:56:29  dana  01a0e997-1d3f-7542-b42f-c6b6eba5c031  prompt  Deploy the billing service to staging. Use the key [REDACTED] for the S3 bucket.
```
{{< /cli >}}

An exact-value search finds a prompt or a reply whose whole text is the value. It works under redact mode too, because Straza keeps the hash of the original text. A token inside a longer message is not found this way.


{{< details summary="What the lists, the search and the commands cover" >}}
- A search covers the days and the filters you chose. Pick **All days** to look for something older. A text that is stored in an S3 bucket is found by its exact value only.
- A Straza session ends after 12 hours by default. When the same window of the coding tool goes on in a new session, the console shows both as one conversation. A client of release 2.5 or older does not name its window, so its sessions stay apart.
- **Group by** adds up the numbers for each [sponsor]({{< relref "concepts/identities.md#a-sponsor" >}}) or each swarm, which is the fleet label of an agent.
- The button with three dots on an opened conversation exports it as text or as JSON lines.
- To open a conversation by the id of a session, pick **Open a session by its id** under **More**.
- `strazactl sessions transcript` takes one session and prints its first 1,000 turns.
- To read conversations, your role needs the scope `transcripts:read`. The tool calls and the numbers of denied calls and approvals also need `audit:read`, the machine and the folder `sessions:read`, and the sponsor and the swarm `identity:read`. The page leaves out what you may not read and says so. The chip beside its title needs `config:read`.
{{< /details >}}


{{< details summary="Who read a recorded conversation" >}}
The audit log also says who read a recording. A person or an admin API token that opens a conversation or a session, reads a list of them or searches the texts leaves a record with their name. That holds for the console and for strazactl.

- **Read a recorded conversation** names the person whose text it is. The same reader has one such record for the same conversation in ten minutes, however often they come back to it.
- **Listed recorded conversations** is a list or a search. It names everybody whose text was on it. When the console loads the same list again within the same ten minutes of the clock, such as 14:30 to 14:40, a new record comes only when somebody new is on it. A search has a record also when it finds nothing. The record says that somebody searched, and never the text they searched for.

strazad writes the record before it sends the text. When it cannot, it answers with an error and sends no text.

To find them all, type `transcripts.` into the search field of **Audit**. To find who read one person's text, pick that person under **User** as well. That finds the lists the person was on, too.
{{< /details >}}


The audit log holds the fact of the recording without repeating the text: the byte count, the hash of the full original, the mode and the session.

{{< console >}}
{{< clicks "Audit" "Kind of record" "Recording" >}}

{{< shot name="audit-recording" caption="**Recording** under **Kind of record**, where a prompt record keeps its size, its mode and a hash, never the text." >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --user dana --limit 3
```
{{< /command >}}

```text
#247 [dana] {"data":{"contentBytes":80,"contentHash":"sha256:a6837a1d815a71f1dfcc09d7451b76bbe03ca52724294c08177b53ca70e3ef1c","mode":"redact","session":"01a0e997-1d3f-7542-b42f-c6b6eba5c031","truncated":false},"type":"straza.audit.prompt"}
```

The listing is cut to the prompt record.
{{< /cli >}}

## Retention and where the text lives {.nostep}


strazad deletes recorded turns and its copies of them after `governance.captureRetention`, 30 days by default. The text sits inline in the relational store, and the enterprise profile can send bodies to an S3-compatible bucket with `capture.bodyStore.type: s3`, where the bucket's lifecycle rule becomes the retention and reads stay transparent to the console and the CLI. On a standalone host the inline store is the only option. Both settings live in the strazad config file, and the chip beside the Transcripts title shows them on hover.

## Undo {.nostep}


Turning recording off takes effect in a running session as soon as its machine holds the new policy snapshot, and in every new session at its start, because recording is off unless an active matching set says otherwise. In the console, pick `No recording` in the same Change sheet and publish, or turn the set off with **More** and **Turn off**. In a terminal, `strazactl policy deactivate session-recording` turns the set off. Turns already stored stay until retention removes them.


Two limits matter before you rely on redact for compliance. The battery masks shapes it recognizes and nothing else, so a password pasted as plain words is stored as typed. Redaction happens on the agent's machine before spooling, which is what keeps the value off the wire, so an unmanaged install that a user can edit is advisory here as everywhere else.
