---
title: What the agent reads back
description: The exact words an agent reads from Straza, from the rule at session start to a deny, a pending approval, a ticket, the built-in approval tools and whoami.
summary: >-
  An agent reads Straza's words in two places: one sentence when its session starts, and an answer
  on each call that does not run at once. A deny carries the rule's own reason, and a held call
  names who decides and where. Straza fails closed, so a call it cannot decide is denied with
  what to fix.
pagetype: reference
weight: 80
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: An Alpine Linux container against a standalone server, as alice holding the application role dev, with hook payloads piped into straza hook, gateway calls sent through straza mcp, and an admin deciding with strazactl, which no longer decides, so a person now decides in the console, on the self-service page or on a phone. approval.gatewayHoldSeconds was 3, so a held gateway call answered pending after three seconds. The answers to the held calls and the pending ticket were recorded again on 2026-12-27 on a server of the same kind at v1.0.0-2539-gbcb43a0d1, where lena denied the request in the console
  date: 2026-10-06
applies_to: both
aliases:
  - /guides/govern-an-agent/knowledge-packs/
keywords: deny reason banner pending approval ticket approval_await approval_request approval_status agent model
---


An agent under Straza reads Straza's words in two places: one sentence when its session starts, and an answer on each call that does not run at once. This page quotes each one as the product writes it, so you can write the instructions your agent follows and recognise every answer in a transcript. Angle brackets mark the parts that change, such as `<ref>` for the id of an approval request.

## At session start


When a session starts, the session-start hook checks in with the server and hands the harness one sentence as context for the model. The server writes it into its check-in answer, and a client that talks to a server too old to send one uses its own copy. Claude Code and Codex read it from `hookSpecificOutput.additionalContext`, and Gemini reads it from a top-level `additionalContext`:

```text
When Straza denies a tool call, tell the user, follow the reason it gives, and do not work around it.
```

The sentence is the same for every session and names no user, role or server. It stays in the model's context for the whole session, so it holds only what changes how the agent acts. In Claude Code the main conversation reads it and its subagents do not.

The reason in a deny carries the next step. When the reason says a person can approve the call, as the answers for a held call and a ticket below do, the agent waits for the decision. The object checks below that refuse a malformed argument say what to correct. A refusal caused by a fault that passes on its own, such as a server out of reach, asks for one more try and then tells the agent to tell the user. A deny that names no next step is a policy decision, and the same call is denied again while the policy stands.


When a policy records the session's conversations, the context on Gemini ends with one more sentence, because Gemini shows the person no line at session start. With secrets masked it reads as below, and with recording word for word it ends `recorded word for word in the audit log.`

```text
By policy, the prompts and responses of this session are recorded with secrets masked in the audit log.
```


For Claude Code and Codex the hook also returns `systemMessage`, one line for the person at the keyboard. It starts with a shield symbol and `Straza active:`, then names the user and the host of the server, and it ends with a notice when a policy records the conversations. A run without a screen, such as `claude -p` or `codex exec`, shows no such line. Gemini gets the context only.


When the session cannot start, the session-start hook exits with code 2 and a reason that starts `Straza:`, followed by the sentence that says why. That is the server's own refusal, or the sentence of the Straza background service when it does not run or holds no enrollment for the user. Until a session starts, every tool call is denied. The reason is that sentence of the service, or `Straza: no active Straza session, because the last start was refused: <reason>` after a refusal of the server, or else `Straza: no active Straza session. Restart the session so straza can check in`. [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md" >}}) shows the refusal a server gives a machine below its attestation minimum.

## How each harness receives a deny


A hook answers in its harness's own format. The gateway answers every client in the same MCP format.

| Where the call ran | What the harness receives |
|---|---|
| Claude Code hook | `"permissionDecision":"deny"` with the reason in `permissionDecisionReason` on stdout, the reason again on stderr, and exit code 2. |
| Codex hook | The reason on stderr and exit code 2. Codex reads stderr on a block and ignores stdout. |
| Gemini hook | `{"decision":"deny","reason":"<reason>"}` on stdout. Gemini ignores the exit code. |
| The gateway | A tool result with `"isError":true` and the reason as its text. |

This is a deny as Claude Code receives it, from a rule that has no reason of its own:

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Straza: blocked by policy rule dev-rules/no-force-push"}}
Straza: blocked by policy rule dev-rules/no-force-push
```

## The reason in a deny


A rule's own `reason` is passed on word for word, so the clearest denies come from rules that say what to do instead. Each case below names the reason the agent reads.

Deny rule with a `reason`
: The rule's reason. The sample rule of the standalone starter policy reads `Straza starter policy: this sample rule denies echo straza-should-block-this, so you can see what a denied call looks like. An admin can delete it in the standalone-starter PolicySet.`

Deny rule without a `reason`
: `Straza: blocked by policy rule <set>/<rule>`

MCP tool that no role of the session reaches, seen by a hook
: `Straza: no role of yours has access to MCP tool <server>/<tool>. Ask an admin to give a role you hold access to it, or to allow it by policy.`

Tool of an MCP server named `straza` that Straza's gateway did not list to this window, seen by a hook
: `Straza: denied, because the tool "<tool>" did not come from Straza's own MCP server in this window. If another MCP server is named straza, give it another name. If not, restart the coding tool, so that it loads Straza's tools again.` No rule changes this answer.

Local tool such as `shell.exec` that no rule allows, on an enterprise server
: `Straza: <tool> is not permitted by default in this profile. Ask an admin for a policy rule that allows it.`

Harness tool that Straza does not classify, such as one a harness release added, that no rule names, on an enterprise server
: `Straza: <name> is a harness tool Straza does not classify, so this profile denies it. To allow it, an admin adds a policy rule with tools: [other] and toolNames: {allow: [<name>]}.`

The same tool from a client too old to send its name
: `Straza: this harness tool is one Straza does not classify, and the client sent no tool name, so no rule can allow it. Update the Straza client or the agent kit on this machine, then ask an admin to allow the tool by name.`

Classifier that says no, under a rule with `mode: classify`
: `Straza: classifier: <the classifier's reason>`

Confirmation rule met by an autonomous AI agent
: `Straza: rule <set>/<rule> requires the requester's confirmation; an autonomous session has no human to confirm`

Gateway call for a tool the session cannot see
: The JSON-RPC error `unknown tool "<name>"`, the same answer as for a tool that does not exist. A name over 256 bytes is quoted as its first 256 bytes followed by `... (<n> bytes)`, its full length.

MCP server at the gateway that waits for its secret
: The JSON-RPC error -32602 `Straza: the MCP server <server> has no stored secret yet, so its tools cannot be used. Ask an administrator to store it in the console under MCP servers, then try again. This call did not run.`

Paused MCP server at the gateway
: The JSON-RPC error -32602 `Straza: an administrator paused the MCP server <server>, so its tools cannot be used now. Ask an administrator before you try again. This call did not run.`

MCP server at the gateway that does not run
: The JSON-RPC error -32602 `Straza: the MCP server <server> is not running, so its tools cannot be used now. Try again in a few minutes. If it stays like this, ask an administrator to look at it in the console under MCP servers. This call did not run.`

MCP server at an address that has not given Straza its tools yet
: The JSON-RPC error -32602 `Straza: strazad could not get the tools of the MCP server <server>, so they cannot be used now. Try again in a few minutes. If it stays like this, ask an administrator to look at it in the console under MCP servers. This call did not run.` The server does not answer, or it refuses Straza when it asks for the tools.

Gateway call whose credential is missing
: The JSON-RPC error -32000 `Straza: the call was not sent to the MCP server <server>: <cause>.` The cause says whose credential is missing and who sets it, as [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}) and [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) show. On a server's own endpoint the answer is a tool error that reads `Straza: <cause>`.

Rate limit for that server at the gateway, used up
: `Straza: rate limit exceeded for the MCP server "<server>" (<n> rps). Wait a few seconds, then try the call once more. If it is denied again, tell the user.`

Rate limit for all sessions of one user together on that server, used up
: `Straza: rate limit exceeded for the MCP server "<server>": all your sessions together may make <n> calls a second. Wait a few seconds, then try the call once more. If it is denied again, tell the user.` The number is five times the server's rate for one session.

Gateway call whose request body is larger than `server.mcpMaxBodyBytes`, 4 MiB by default
: The JSON-RPC error -32600 `Straza: this MCP request was not read, because its body is larger than <limit> bytes, the most the Straza gateway reads in one request (server.mcpMaxBodyBytes). Send less in one call, for example a file's path or address instead of its content, or ask a Straza administrator to raise server.mcpMaxBodyBytes.` The Straza server never read the call, so it decided nothing and wrote no audit record.

Gateway call whose request holds more than 100,000 values
: The JSON-RPC error -32600 `Straza: this MCP request was not read, because it holds more than 100,000 values, the most the Straza gateway takes in one request. Send the data in smaller calls, or pass a file's path or address instead of its content.` The Straza server counted the values before it decoded the call, so it decided nothing and wrote no audit record. No setting changes this limit.

Gateway call whose request is nested more than 128 levels deep
: The JSON-RPC error -32600 `Straza: this MCP request was not read, because it is nested more than 128 levels deep, the most the Straza gateway takes in one request. Flatten the arguments.` As with the limit on values, nothing was decided and no audit record was written.

Gateway call while the Straza server's memory budget is full
: The JSON-RPC error -32000 `Straza: this MCP request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was done. Try the call again in a few seconds, or send less data in one call.` It comes on HTTP 200 with the call's id, so the MCP connection stays open. When the budget is so full that the server refuses the call before it reads its body, it answers HTTP 429 with `Retry-After: 2` and no call id, and the straza bridge ends the agent's line with `The Straza server was too busy to take this call, so nothing was done. Try the call again in a few seconds, or send less data in one call. If it keeps failing, tell the user that the Straza server refuses calls as too busy.` Nothing was decided and no audit record was written. [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) gives the budget and what each call is charged.

Gateway call that needs more memory than the whole budget
: The JSON-RPC error -32000 `Straza: this MCP request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was done. Send less data in one call, or ask an admin to raise the server's memory limit.` The server runs such a call only while no other request is in flight, so on a busy server the agent keeps getting this answer until it sends less in one call or you raise the server's memory limit. Nothing was decided and no audit record was written.

Call of `straza__draft_submit` while the Straza server's memory budget is full
: `Straza: this draft request was not run, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds, or split the draft into smaller drafts.` A draft is charged 200 times its text. When that charge alone is above the whole budget and other requests are running, the sentence is `Straza: this draft request was not run, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Split the draft into smaller drafts, or ask an admin to raise the server's memory limit.`

Call under a rule with `mode: serverCheck` whose input is over a limit of the Straza server
: The call is denied with one of three sentences. Over 100,000 values: `Straza: this tool call was not decided, because its input holds more than 100,000 values, the most Straza takes for one decision. Split the input into smaller calls.` Nested more than 128 levels deep: `Straza: this tool call was not decided, because its input is nested more than 128 levels deep, the most Straza takes for one decision. Flatten the input.` Larger than `server.maxBodyBytes`, 1 MiB by default: `Straza: this tool call was not decided, because its input is larger than <limit> bytes, the most Straza reads for one decision (server.maxBodyBytes). Send less in one call, for example a file's path instead of its content, or ask a Straza administrator to raise server.maxBodyBytes.` A straza client up to 2.3.0 puts the sentence inside `Straza: the server refused this session for <action> (...) and re-checkin could not restore it`, although the session is not lost.

Call under a rule with `mode: serverCheck`, or under a rule that needs approval, while the Straza server's memory budget is full
: The straza client asks the server again by itself, at most twice, and waits up to two seconds before each try. If the budget is still full, the call is denied with `Straza: this tool call was not decided, because the Straza server is handling as many large requests as its memory allows right now. Try the call again in a few seconds.` When the input alone needs more memory than the whole budget and other requests are running, the sentence is `Straza: this tool call was not decided, because its input needs more memory than the Straza server has for one request while other requests are running. Split the input into smaller calls, or ask an admin to raise the server's memory limit.` Nothing ran, and the session keeps working. A straza client up to 2.3.0 asks once and denies with `Straza: the server refused this session for <action> (...) and re-checkin could not restore it`. That sentence goes on to ask for a restart of the session, but the session is fine and needs none.

Gateway call whose answer from the MCP server holds a message larger than 16 MiB
: The JSON-RPC error -32000 `Straza: an answer from <server> was larger than 16 MiB, so it was dropped and that connection was closed. Your call may have run. If it asked for a lot, ask for less, for example a smaller range or one page at a time. Check whether it took effect before you send it again.` An answer from a server is capped at 16 MiB for each message, and no setting changes that cap. On a server that runs as a command or in a container, every call in flight on that server when the answer arrives gets this error, because they share one connection.

Gateway call whose answer from the MCP server does not fit in the Straza server's memory budget
: The JSON-RPC error -32000 `Straza: the answer from <server> was dropped, because this Straza server is holding as many large answers as its memory allows right now. Your call may have run. If it only reads, send it again in a few seconds or ask for less data in one call. If it changes something, check the result before you send it again.` The call was sent to the server, and its outcome record has `errorClass` `memory_full`. If Straza drops the answer of a remote MCP server partway through reading it, it also closes the session's connection to that server. The session's other calls in flight there then end with no answer, and the agent reads that they may have run. [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) gives what an answer is charged.

Gateway call whose answer from the MCP server needs more memory than the whole budget
: The JSON-RPC error -32000 `Straza: the answer from <server> was dropped, because it needs more memory than this Straza server may use for one answer. Your call may have run. Ask for less data in one call, with a filter or a smaller page. An administrator can raise the memory limit of the Straza server.` As above, the outcome record has `errorClass` `memory_full`. When Straza drops the answer of a remote MCP server partway through reading it, the connection closes the same way.

Gateway call on an MCP server that speaks only a newer MCP revision than Straza
: The JSON-RPC error -32000 `Straza: the MCP server <server> did not get the call, because the server answered with the MCP revision <revision>, which Straza does not speak yet. An administrator sets the server to speak 2025-11-25 as well, or installs a version of it that does.` The server gets no call. The outcome record has `errorClass` `upstream_failed`.

Gateway call that the MCP server answers with a request for more input
: The JSON-RPC error -32000 `Straza: the MCP server <server> asked for more input instead of finishing the call. Straza does not pass such a request on, so the call is not finished. The same call gets the same answer, so tell the user.` Straza sends the call to the server once and never again on its own, so one approval still covers one call. The outcome record has `errorClass` `upstream_failed`.


Only a session whose roles have access to the server reads one of these four answers. Any other session gets the answer for a server that does not exist, so the gateway does not reveal which servers there are. A server that gave its tools once and then went away keeps them in the list, and a call to it fails with the reason. On the server's own endpoint every method gets the sentence. Only the answer to a tool call ends with `This call did not run.`


The gateway leaves a tool that policy denies out of the session's tool list, so a call to it gets `unknown tool`. With `apps.catalog.policyFilter` set to false, the tool stays listed and the call gets the policy's reason instead.

## A call on a server that limits roles to some objects


A server can pin an object type in its manifest, such as ghapp with its repos, and each role on it then covers every repo or a named list. The gateway checks each call to such a server against every role of the session that binds the tool, after the rate limit and before any policy runs, so no rule can allow a call this check refuses. A session's tool list still shows every tool a held role binds, so an agent learns which repos its roles cover from the refusal. Like a policy deny, the refusal is a tool error. A hook never runs this check.

Object that none of the session's roles covers
: `Straza: <tool> on <value> was refused: none of your roles on <server> covers that <type>. Your roles cover <tool> on <v1>, <v2> and <n> more. Check the <type>'s name, or ask an admin for a role that covers it.` The middle sentence names up to ten objects the session's roles name, and it is left out when they name none.

Tool that can reach every object, with no role on every object
: `Straza: <tool> on <server> can reach every <type>, so only a role on every <type> may call it, and none of your roles on <server> is one. Ask for a role on every <type>, or use a tool that names the <type>.` A tool marked `credential`, and a tool the pinned block leaves out, read the same.

Call without the argument that names the object
: `Straza: <tool> needs the <type> it works on in its argument <argument>, and this call carries none. Send <argument> as a string, then try again.` When the argument is there but not a string, the sentence reads `Straza: <tool> needs the <type> in its argument <argument> as a string, and this call sends another type. Send <argument> as a string, then try again.`

Argument sent twice under two spellings, such as `repo` and `Repo`
: `Straza: <tool>'s arguments carry both <argument> and <other>, and <server> might read either. Send <argument> once, as its input schema spells it, then try again.`

Arguments that two readers could read apart
: `Straza: <tool>'s arguments could not be read the same way by Straza and by <server>: <fault>. Send each argument once, in one JSON object, then try again.` The fault is one of `a key appears twice`, `they are not valid UTF-8`, `they are not a JSON object`, `they nest deeper than 128 levels`, `there is data after the arguments object` and `they are not valid JSON`.

Tool whose mark or input schema changed since an admin pinned it
: `Straza: <tool> on <server> changed how it names its <type> since an admin pinned it, so roles on some <plural> cannot use it until an admin publishes the change. Ask an admin to review <server>'s <Plural> tab.`

Object checks turned off by `apps.objects.enabled`
: `Straza: Straza's <type> checks are off on this deployment, so only a role on every <type> may call <tool> on <server>. Ask an admin to turn apps.objects.enabled back on, or for a role on every <type>.`


The argument sentences come before any role is read, so a session with a role on every repo meets them too. The agent fixes the argument and sends the call again, as each of those sentences says. For an object no role covers, the agent relays the sentence to the person and does not try the call on other repos. That sentence asks the agent to check the repo's name or to ask for a role that covers it. A value the list does not hold still makes Straza list the server again, at most once a minute, so a call on a renamed repo passes after about a minute. Every other sentence here is for the person too, so the agent passes it on and follows the reason.

## When Straza cannot decide


Straza fails closed. When a hook cannot prove its decision, it denies, and the reason says what is wrong and what to do.

No background service on the machine
: ``Straza: Straza's background service isn't running on this machine, so this command can't reach your Straza session. Run `straza doctor` to see why, or ask IT to reinstall Straza. On Linux, `systemctl status straza-service` shows why.`` On Windows the last sentence reads ``On Windows, `Get-Service straza-service` shows whether it runs, and the Application event log under straza-service shows why it stopped.``, and on macOS ``On macOS, `sudo launchctl print system/ai.straza.service` shows whether it runs, and /opt/straza/log/service.log shows why it stopped.`` A service started with `STRAZA_HOME` set is named by that path instead, with the hint to start it with `straza service` in a shell that has the same `STRAZA_HOME`.

No enrollment for the user in the service
: ``Straza: This machine isn't enrolled for you yet. A person runs `straza enroll --server <strazad url>` and signs in with their work account. An AI agent runs `straza enroll --server <strazad url> --headless` with its registered key or the client secret IT installed for it.``

An AI agent's key from `straza keygen` for the user, and no enrollment yet
: ``Straza: This machine isn't enrolled for you yet. This OS account holds an AI agent's key from `straza keygen`. Once an admin has registered its public key, run `straza enroll --server <strazad url> --headless`.`` On a machine whose managed configuration names the server, this sentence and the one above leave out `--server <strazad url>`, because the service enrolls at that server.

No session on the machine
: `Straza: no active Straza session. Restart the session so straza can check in`

No session on the machine, because the server refused the window's last start
: `Straza: no active Straza session, because the last start was refused: <reason>`

Session the server revoked over the kill-switch push
: `Straza: session revoked (<reason>). Tool calls stay denied until a new session starts and checks in again. If only this session was revoked, that check-in starts a new session. If the device or user was disabled, the check-in is refused until an administrator re-enables it. Inform the user and stop.`

The same for the `straza mcp` of a window
: `Straza: session revoked (kill-switch push from the server). Nothing runs under it until a new session starts. If only this session was revoked, the user starts a new one by opening a new window of the harness. If the device or user was disabled, that is refused until an administrator re-enables it. Inform the user and stop.`

The same for a `straza mcp` that the harness did not start itself, and without `Straza: ` for a git command in a plain terminal
: ``Straza: session revoked (kill-switch push from the server). Nothing runs under it until a new session starts. If only this session was revoked, the user starts a new one by opening a new window of the harness or by running `straza connect` in a terminal. If the device or user was disabled, that is refused until an administrator re-enables it. Inform the user and stop.`` For a harness other than Claude Code it leaves out ``or by running `straza connect` in a terminal``.

Gateway call that the server refused again after the client renewed the session
: `Straza: the server did not accept this session, although the client renewed it once. The call did not run. Try again in a minute. If it keeps failing, ask your administrator to run straza doctor on this machine.`

Token expired past the offline grace
: `Straza: session token expired <age> ago and the offline grace period (<grace>) is exhausted.`, then sentences that say Straza cannot verify current policy, that this is a connection problem and not a policy decision, and that the agent tries the call once more in a minute and tells the user to check the network and run `straza doctor` if it is denied again

Renewal refused by the server
: `Straza: session revoked (<the server's sentence>).`, then the same sentences as a revocation push gives, because a refused renewal marks the session revoked

Newer policy on the server that the machine could not fetch or store
: `Straza: this session's policy is out of date: the server holds a newer policy that straza could not fetch.`, then the cause, such as a snapshot the machine cannot verify, and a sentence that says tool calls stay denied until straza can fetch the current policy. On a full disk the cause reads `The server sent the newer policy, but straza could not check or store the snapshot on this machine: <folder>: <cause>.`

Approval needed while the server cannot be reached
: `Straza: security layer unreachable for an approval-gated action. Denied (fail-closed). This is a connection problem, not a policy decision. Try the call once more in a minute, and if it is denied again, tell the user.`

Database out of reach while the server looks up an approval
: `Straza: this call needs an approval, and the Straza server could not reach its database to check for one, so the call did not run. Denied (fail-closed). Try the call once more in a minute. If it is denied again, tell the user to ask the Straza administrator to check the server's database connection.`

Database fault while the server reads who decides the approval
: `Straza: this call needs an approval, and Straza could not read the user record that says who decides it, so the call did not run. Denied (fail-closed). Try the call once more in a minute. If it is denied again, tell the user to ask the Straza administrator to check the strazad log.`

Too many new approval requests in the last minute
: `Straza: this call needs a new approval request, and too many were opened for this session or this user in the last minute, so none was opened and no person was asked. Wait a minute, then try again. If it is refused again, tell the user.` A session opens at most 5 new requests at once and then 5 a minute, and a person 10 at once and then 10 a minute. Asking again for a call whose request is still pending spends nothing.

Nobody who can be asked for the approval
: `Straza: approval cannot be routed: <cause>. Denied (fail-closed)`

[Working offline]({{< relref "guides/govern-an-agent/enroll-a-machine.md#working-offline" >}}) explains the grace and its defaults.

## A file that was not sent


A tool of a REST API server can take a file. Your agent gives it a path, and `straza mcp` sends that file from the machine it runs on. Each answer below says why a file was not sent, or why it did not arrive whole. The API never got the whole request in any of these cases. With several files in one call it can have got the first ones. When a sentence starts with `Straza:`, the agent does not try again, unless the sentence asks for one more try.

### Before anything is sent

These answers come from the Straza client, and no byte of the file has left the machine.

File outside the folder the harness works in
: `The file <path> lies outside <folder>, the folder this harness works in, so nothing was sent. Copy it into that folder and give the new path.` A link that points out of the folder reads the same.

No file at that path
: `There is no file <path> in <folder>, the folder this harness works in, so nothing was sent. Check the path, then call the tool again.`

Folder, pipe, socket or device
: `<path> is not a plain file, so nothing was sent. Give the path of a file, or pack a folder into one file first.`

Name that cannot be sent
: `The name of <path> holds a quote, a backslash or a character that cannot be sent, or has more than 255 bytes, so nothing was sent. Give a copy with another name.`

File that the system does not let the user read
: `The file <path> cannot be read (<cause>), so nothing was sent. Give another file, or tell the user that this one cannot be read.` The cause is the system's own, such as `permission denied`.

File of another type, or over the tool's limit
: `The file <path> is <type> with <size>, and the tool <tool> takes <types> up to <limit>. Nothing was sent. Give another file.`

Arguments that do not fit the tool
: `The tool <tool> was not called, because <reason>. Nothing was sent. Correct the arguments, then call the tool again.` For a value that is no path the reason reads `the argument <name> takes the path of a file and got <value>`. For more than 10 files it reads `the argument <name> is file number 11 of the call, and a call holds at most 10`.

Harness started in the home folder or a folder above it
: `Straza: this harness was started in <folder>, which is the home folder or a folder above it, so no file can be sent from here. Tell the user to start it in a project folder.`

Harness started at the root of a drive
: `Straza: this harness was started in <folder>, the root of a drive, so no file can be sent from here. Tell the user to start it in a project folder.`

Folder of the harness not known
: `Straza: the folder this harness was started in is not known, so no file can be sent from here. Tell the user to start it in a project folder.`

Policy rule that forbids reading the file
: `Straza: this machine's policy forbids reading <path> (<reason>), so nothing was sent. Tell the user.` The reason is the rule's own.

Approval that a rule asks for before the read
: `Straza: the rule <set>/<rule> asks for an approval before this file is read, and a file that a tool sends cannot wait for one, so nothing was sent. Tell the user that an administrator can change that rule to leave this file out and have the tool call itself wait for an approval.`

Server check that a rule asks for before the read
: `Straza: a rule with mode serverCheck asks the Straza server to check this read, and the path of a file that a tool sends stays on this machine, so nothing was sent. Tell the user that an administrator can change that rule to leave this file out.`

Policy that could not be checked
: `Straza: this machine's policy could not be checked, so nothing was sent. Tell the user to run straza doctor.`

Background service older than `straza mcp`
: `Straza: the Straza service on this machine is older than straza mcp and cannot judge a file that a tool sends, so nothing was sent. Tell the user to finish the update of the Straza client, which restarts the service.`

### On the way to the server

These answers come from the Straza client too.

File that changed after it was checked
: `The file <path> changed after it was checked, so <tool> did not get the whole request. Call the tool again.`

File that cannot be read to its end
: `The file <path> could not be read to its end, so <tool> did not get the whole request. Call the tool again. If this repeats, tell the user.` A network drive that went away during the upload does that.

Connection that broke before the last byte
: `The connection broke during the upload, so <tool> did not get the whole request. Call the tool again.` When it breaks after the last byte, the agent reads that the call may or may not have run, as for every other call.

Size limit of a proxy in front of the Straza server
: `A proxy in front of the Straza server refused the file because of its size (HTTP 413), so the tool did not run. Tell the user that an administrator raises that proxy's limit for request bodies.` When the proxy refuses even the short request that only describes the file, the sentence says `refused the call` in place of `refused the file`.

Time limit of a proxy in front of the Straza server
: `A proxy in front of the Straza server broke off the upload, probably because it took too long (HTTP 499), so <tool> did not get the whole request. Tell the user that an administrator raises that proxy's time limit for a request.` Traefik answers 499, and NGINX 408.

### From the server


Upload address that the API did not hand out
: `Straza did not send the call, because the address is not one that <tool> answered to a call of yours. Reserve the upload first, then give the address whole, with the part after #. Correct the arguments and call the tool again.` The tool takes only an address that another tool of the same server handed to the same person or agent, as [Send a file]({{< relref "guides/serve-mcp-apps/send-a-file.md#send-a-file-to-an-address-the-api-hands-out" >}}) shows. Straza appends the part after `#` to that address.

Upload address on another host
: `Straza did not send the call, because the address is at <host>, and the tool <tool> sends files only to <hosts>. Correct the arguments and call the tool again.`

Upload address that is not plain https on port 443
: `Straza did not send the call, because the address is not a plain https address on port 443. Give it exactly as <tool> answered it. Correct the arguments and call the tool again.`

Server busy with other files
: `The Straza server is busy with other files, so nothing was sent. Call the tool again in a few seconds.`

Two files of the same person on their way
: `Two of your files are being sent already, so this one was not. Call the tool again when one of them is done.`

Upload that hardly moves
: `The upload moved less than 1 MB in a minute and was stopped, so <server> did not get the whole request. Check the network, then call the tool again.`

Approval that was gone before the upload
: `This call needs an approval that it does not have any more, so nothing was sent. Call the tool again to ask for a new one.`

Approval that stopped counting during the upload
: `The approval for this file does not count any more, so <server> did not get the whole request. Call the tool again to ask for a new one.` Another call used it, or a person denied the same call since.

Session, role, rule, approver or server that changed during the upload
: `Straza: your access changed during the upload (<reason>), so <server> did not get the whole request. Tell the user.` The reason names what changed, such as `the server was stopped or changed` or `the person who approved the call may not decide it any more`, or says that strazad could not check.

API that closes the connection in the middle of a file
: `Straza: the server of <server> closed the connection before it had the whole request, so the call did not run to its end. Try the call once more. If it fails again, tell the user.`

Client that is too old, or a client other than `straza mcp`
: `Straza: the tool <tool> takes a file, and this client sent text. Nothing was sent. Tell the user that sending files needs a newer Straza client on this machine.` A client that describes the file in another form than strazad knows reads `Straza: this client describes the file for the tool <tool> in a form that strazad does not know (<reason>).` and the same two sentences after it. When it sends the files in such a form, it reads `This client sent the files for <tool> in a form that strazad does not know, so <server> did not get the whole request.` and the last one.

## A call held for a person


A rule with `mode: approve` holds a call until a person decides. The hook and the gateway hold it in different ways, and the agent reads different answers.

{{< diagram name="approval-hold" caption="On the gateway a held call stays open while a person decides. In a hook the call is denied at once with a reference, and the same call passes once after approval." >}}

### In a hook


The hook never waits. It denies the call at once, names who was told and where a person decides, and gives the agent a reference:

```text
Straza: approval requested (notified roles [release-approvers]); a person decides on the self-service page (http://127.0.0.1:8420/self-service/approvals), the console, or an enrolled phone. Wait for the decision with the straza__approval_await tool, then retry (ref 01a2b6fa-d510-7a6e-a97f-8a10b10f4a78)
```

The page address comes from the server's `server.publicUrl`. The last sentence names `straza__approval_await` only when the session's policy allows that tool. Otherwise it reads `Retry this exact call after approval (ref <ref>)`.


After a person approves, the same call made again is allowed once, within the rule's `retryTTLSeconds`, and the harness receives a plain allow. A second retry opens a new request, because one approval runs one call. After a person denies the request, the same call made again in the same session is denied until the request's decision window, the rule's `timeoutSeconds`, ends, and no new request opens. The answer names the person and the reference:

```text
Straza: approval denied by lena (ref 01a2b6fa-d510-7a6e-a97f-8a10b10f4a78). A person denied this exact call, so it did not run, and the same call stays denied until 2026-12-27T10:15:21Z. Change the call, or tell the user that it was denied.
```

When that person typed a reason, the answer ends with it, for example `Their reason: not in the change window.` What follows `Their reason:` is the person's own text.

`straza__approval_status` and `straza__approval_await` also report a denial, as `"state":"denied"`, with the reason in `decided_reason`.

A call with other arguments asks again, unless the rule sets `binding: tool`. A file, web fetch or subagent call asks again when it names another path or address, comes from another tool, or carries other content or another prompt. For a Python kit call, and for a call whose harness sent no input, only the tool and the path count. While a request waits, a call from the same session that its approval would cover joins it. Any other call opens its own request.


Three answers deny a call that needs an approval, by a hold or by a ticket. No request opens and nobody is asked:

Straza client older than 2.2.0, on a file, web fetch or subagent call
: `Straza: this call needs an approval, but the Straza client on this machine is older than 2.2.0 and does not send the call's input, so an approval could not be tied to this exact call and the call did not run. Denied (fail-closed). Tell the user to update Straza on this machine to version 2.2.0 or later.`

Malformed hash of the call's input, sent by the client
: `Straza: this call needs an approval, but the Straza client sent a malformed hash of the call's input, so no approval could be tied to this exact call and the call did not run. Denied (fail-closed). Tell the user to reinstall or update the Straza client on this machine.`

Session the server no longer knows, on a file, web fetch or subagent call whose client sent no input
: `Straza: this call needs an approval, but its session is not known to the server any more, so the call did not run. Denied (fail-closed). Start a new session and make the call again.`

A rule that names no approver role sends the request to the person behind the agent, its sponsor. A person with no sponsor confirms their own call, and the answer reads:

```text
Straza: this call needs the requester's confirmation, on the requester's enrolled phone, or Approvals on the self-service page (http://127.0.0.1:8420/self-service/approvals) in a browser set up to approve; wait for it with the straza__approval_await tool, then retry (ref 01a2b6fa-dc42-7a11-888e-698064d93dba)
```

With `approval.unsignedOwnDecisions` on, the places named are the same as for a request to an approver.

### On the gateway


The gateway keeps the call open while a person decides, until the rule's decision window ends or `approval.gatewayHoldSeconds` passes, 120 seconds by default. An approval in that time runs the tool, and its result comes back like any other. When the approval arrives, Straza checks the caller's roles and the policy once more before the call runs, and whether the approval still counts. The other endings below are tool errors. When the session, the user or the device was revoked during the wait, the gateway answers HTTP 403 with a sentence that says so.


Straza looks for the call's credential before it asks a person. When it is missing, nobody is asked, and an approval given before stays unused. For an agent that runs on its own token from an identity provider, Straza also checks what it knows without asking the provider, such as whether the agent has an Entra agent identity. The token itself comes after the approval, there and on a server with the credential kind `service_token`. If Straza gets none, the call does not run and the approval is used.

Denied by a person
: `Straza: approval denied by <name> (ref <ref>)`, or `Straza: approval denied by <name> (ref <ref>). Their reason: <reason>.` when the person typed one.

The same call again, while that denial stands inside the decision window
: `Straza: approval denied by <name> (ref <ref>). A person denied this exact call, so it did not run, and the same call stays denied until <time>. Change the call, or tell the user that it was denied.` No new request opens.

Window over with no decision
: `Straza: approval request expired after <n>s with no decision (ref <ref>)`

The rule changed while the call waited, and the same call was sent again and opened a new request
: `Straza: the rule for this approval or its deciders changed while the call waited, so request <ref> was closed. The call did not run. Send the call again to ask under the rule as it is now.`

Hold over first, while the window is still open
: `Straza: approval pending (ref <ref>), <n>s left in the decision window; a person decides on <where>. Wait for the decision with the straza__approval_await tool, then retry the call. An approval within the window lets the retry proceed.`

Approval already used for this call
: `Straza: approval <ref> allows one run of this call, and that run already happened or its time ran out, so this call did not run. Send the call again to ask for a new approval.`

Access changed while the call waited
: `Straza: approval <ref> was granted, but your access changed while the call waited, so the call did not run. The approval was not used. Tell the user, and ask your Straza administrator if you still need this access.`

Policy changed meanwhile and denies the call
: `Straza: approval <ref> was granted, but the policy changed while the call waited and now denies the call: <reason> The call did not run, and the approval was not used.`

Policy changed meanwhile and holds the call under another rule or for approvers who do not include the person who approved
: `Straza: approval <ref> was granted, but the policy changed while the call waited and now asks for another approval. The call did not run, and the approval was not used. Send the call again to ask for a new one.`

Person who approved disabled or locked while the call waited, or no longer the requester's sponsor
: `Straza: approval <ref> was granted, but the person who gave it may not decide this call any more. The call did not run, and the approval was not used. Send the call again to ask for a new one.`

MCP server paused or stopped while the call waited, or credential gone
: `Straza: <cause>. The call did not run, and approval <ref> was not used.` The cause is the sentence that a new call would read. Once the server or the credential is back, send the same call again, and it runs on that approval while its time lasts.

Access that the server could not read again
: `Straza: approval <ref> was granted, but the Straza server could not check your access again, so the call did not run. Denied (fail-closed). The approval was not used: send the same call again within <time>. If this keeps happening, ask your Straza administrator to check the server's database connection.` With no time left it ends: `The approval was not used. Send the call again to ask for a new approval.`

The pending answer of a call held three seconds read:

```text
Straza: approval pending (ref 01a2b6fa-e4b5-7ade-aeca-43aefeaba284), 297s left in the decision window; a person decides on the self-service page (http://127.0.0.1:8420/self-service/approvals), the console, or an enrolled phone. Wait for the decision with the straza__approval_await tool, then retry the call. An approval within the window lets the retry proceed.
```

The await sentence appears only when the session's policy allows `straza__approval_await` and the endpoint lists it. `straza mcp <server>`, which serves one server's own endpoint, does not list it, so there the answer says to retry after approval. A retry of the same call within the window runs once after the approval.

## A ticket


A ticket rule, `class: ticket`, never holds a call. The hook and the gateway both answer at once, and the window is the rule's `ticketTTLSeconds` in words:

```text
Straza: approval ticket 01a2b6fa-dc9f-7bc8-bdba-f4e5117f3b22 is pending. A person decides within 24 hours, on the self-service page (http://127.0.0.1:8420/self-service/approvals), the console, or an enrolled phone. Wait for the decision with the straza__approval_await tool (ref 01a2b6fa-dc9f-7bc8-bdba-f4e5117f3b22), or retry this exact call after approval; it fails if denied or expired.
```

After an approval, the next call that matches the ticket exactly runs once, within the rule's `grantTTLSeconds`. It must come under a rule with the same id, and it may come from any session of the same person. After a denial, the same call stays denied until the ticket's window closes:

```text
Straza: ticket 01a112c8-cd1f-7512-a37e-66adb0e987b6 was denied by admin; this call stays denied until 2026-10-07T19:55:12Z
```

Once that window has closed, or a ticket expired with no decision, the next call opens a new ticket.

## The built-in approval tools


The gateway serves three tools of its own, under the server name `straza`, which an agent sees as `straza__approval_request`, `straza__approval_status` and `straza__approval_await`. None of them decides a request, because deciding stays with a person. An agent reaches them through the gateway, with `straza mcp` or at `/mcp`, and only when a policy rule allows them, since no access row reaches them. This rule allows all three:

```yaml
- id: straza-approval-tools
  events: [tool.pre]
  tools: [mcp.call]
  apps: [straza]
  toolNames:
    allow: ["approval_request", "approval_status", "approval_await"]
  effect: allow
```

| Tool | Arguments | What it answers |
|---|---|---|
| `straza__approval_request` | `action`, the concrete call: `tool` with `app`, `tool_name` and the exact `args` for an MCP call, or `tool` with `command` or `argv` for a command. `tool` is `mcp.call` or `shell.exec`, and any other tool is refused. `reason`, optional words for the approver. | It opens a ticket for that call, or joins the one already pending, and answers `ref`, `state` and `expires_at`. Only a ticket rule accepts it. |
| `straza__approval_status` | `ref` | The request's `state`, `class` and `expires_at`, and once they are set `decided_by`, `decided_reason` on a denial, `grant_expires_at`, `consumed_at` and `consumed_by`. It changes nothing. |
| `straza__approval_await` | `ref`, and `max_wait_seconds` from 1 to 60, 30 by default | The same fields and `timed_out`, after waiting up to that bound for a decision. A timeout is not a deny, and the request stays open. |


Both readers take the reference of a hold as well as a ticket. This is `straza__approval_status` on a ticket that was approved and then used, where `consumed_by` names the session that ran the call:

```text
{"class":"ticket","consumed_at":"2026-10-06T19:55:04Z","consumed_by":"01a112c8-36bd-72b7-9cee-6ec95f436c46","decided_by":"admin","expires_at":"2026-10-07T19:54:33Z","grant_expires_at":"2026-10-06T20:55:04Z","ref":"01a112c8-3763-7b54-b66d-076b8d98aabc","state":"approved"}
```


`straza__approval_request` decides an MCP call it describes the way the gateway decides the real call, so it refuses what the real call would be refused. It also refuses a call that a ticket cannot cover. Each answer says why:

Already allowed by policy
: `Straza: no approval needed. The described call is already allowed by policy; just make the call`

Gated by a hold
: `Straza: that action is gated by an interactive approval (a hold), not a ticket. A hold is decided in-line while the real call blocks. Make the real call and a person is prompted; approval_request opens day-scale tickets only`

Denied by policy
: `Straza: denied by policy. The described call would be denied (<reason>); an approval ticket cannot override a deny`

Not a tool this session can call
: `Straza: <app>:<tool> is not a tool this session can call, so no approval can be requested for it. Check the app and tool name, or ask an admin for access to the tool.` Here and in the reason of a deny, a name over 256 bytes is quoted as its first 256 bytes followed by `... (<n> bytes)`.

Too many requests for one server
: `Straza: rate limit exceeded for the MCP server "<app>" (<n> rps). Wait a few seconds, then try the call once more. If it is denied again, tell the user.`

Too many requests for one server from all sessions of one user together
: `Straza: rate limit exceeded for the MCP server "<app>": all your sessions together may make <n> calls a second. Wait a few seconds, then try the call once more. If it is denied again, tell the user.`

A person denied a ticket for this call, and its window is still open
: `Straza: ticket <ref> was denied by <name>; this call stays denied until <time>`

Too many new approval requests in the last minute
: `Straza: this call needs a new approval request, and too many were opened for this session or this user in the last minute, so none was opened and no person was asked. Wait a minute, then try again. If it is refused again, tell the user.` A session opens at most 5 new requests at once and then 5 a minute, and a person 10 at once and then 10 a minute. Asking again for a call whose request is still pending spends nothing.

Nobody who can be asked for the approval
: `Straza: approval cannot be routed: <cause>. Denied (fail-closed)`

Database out of reach while the server looks up an approval
: `Straza: this call needs an approval, and the Straza server could not reach its database to check for one, so the call did not run. Denied (fail-closed). Try the call once more in a minute. If it is denied again, tell the user to ask the Straza administrator to check the server's database connection.`

Action that names a tool other than `mcp.call` or `shell.exec`
: `Straza: approval_request opens tickets for MCP calls and shell commands only. For any other tool, make the real call: a person is asked then.`

Not a concrete call
: `Straza: a concrete call is required. approval_request needs action.tool plus an app+tool_name, a command, or argv (free-text requests are rejected)`

Server or tool missing from an MCP call
: `Straza: approval_request needs action.app and action.tool_name for an mcp.call: the server and the tool of the later real call. Add both, then request again.`

Command or argv on an MCP call
: `Straza: an mcp.call action takes no action.command or action.argv, because the later real call is an MCP tool call and carries neither. Remove them, then request again.`

MCP call without its arguments, under a rule that covers the exact call
: `Straza: this rule's approval covers the exact call. approval_request needs action.args (the exact tool arguments the later real call will use); without them the approved ticket could never be consumed`

Reference the agent does not own, in `straza__approval_status` or `straza__approval_await`
: `Straza: no such approval <ref>`

The not-a-tool answer is the same for a tool that no access row of the session's roles admits, a server that does not exist, and a tool that the session's policy hides, so the answer does not tell them apart. When a role of the session has access to the server and the server is not ready, the answer says why, in the words of [The reason in a deny](#the-reason-in-a-deny). With `apps.catalog.policyFilter` on, the default, policy hides every tool that a rule denies, so a call to such a tool gets the not-a-tool answer and not the denied-by-policy one. Each request for an MCP call spends one call of that server's rate limit, and one of the ceiling all sessions of the same person or agent share on that server, as the real call would. When the server's object checks refuse the call, or its arguments break the tool's input schema, the request is refused as the real call would be, and nobody is asked to approve it. The same holds when the call's credential is missing. Policy alone decides a described command.

A ticket rule that names no approver role goes to the person behind the agent, its sponsor. A confirmation rule, `mode: confirm`, goes to the requester instead. With `selfApproval: true` and no `deciders`, the holders of `straza-admin` decide, and the requester only as one of them. An autonomous agent never gets `selfApproval`, so its sponsor decides. When a rule asks the sponsor, and the agent has none or its sponsor cannot decide, the holders of `straza-admin` decide if the rule sets `selfApproval: true` and the agent is not autonomous. Otherwise the request is refused, and `<cause>` names what failed and the fix, such as `agent "<name>" has no sponsor, and rule "<rule>" names no approver roles. Fix: set the requester's sponsor to a person in your identity manager, or add approve.roles / approve.deciders to the rule`. The audit record of that `straza__approval_request` call is then a deny with the answer as its reason. No ticket opens and nobody is notified. `straza_approvals_unroutable_total` counts the refusal once.


The gateway also serves `straza__draft_submit` and `straza__draft_status`, to a session whose roles include `straza-draft-config`, as [Propose and publish a change]({{< relref "guides/changes/propose-and-publish.md" >}}) shows. To any other session they do not exist, and a call gets `unknown tool "straza__draft_submit"`.

## What this session may do


Every session can call `straza__whoami`. It takes no input and answers for the calling session only: who it acts as, whether that is a person, an AI agent or a service account, who sponsors an agent, the harness, the roles, the Entra agent identity of an agent that holds one, which is the identity a server that trusts Entra sees on the agent's calls, and whether the conversation is recorded. Then it lists every tool on the session's tool list, server by server. For each tool it says whether the call runs without approval or a person approves each call first, and on a server that limits roles to some objects, which objects the tool may touch. A session of alice's agent reads an answer like this:

```text
This session acts as "build-agent", an AI agent sponsored by "alice", through claude-code/2.1.0.
Roles: dev.
Recording: the prompts and responses of this session are not recorded.
Tools this session can call, by server. Each call is still checked when it is made, so a rule on its arguments can deny it.
ghapp:
- pr_create: a person approves each call first; repos: Strazahq/pay-api, Strazahq/pay-web
- repo_list: runs without approval
straza:
- whoami: runs without approval
```

The same facts come as structured content for a client that reads it. The answer never shows a rule's patterns, another user's access, a credential or who decides an approval. Each call of `straza__whoami` writes one audit record.

A rule that denies `whoami` on the `straza` app turns it off. With `apps.catalog.policyFilter` on, the default, the tool then leaves the session's tool list. With the filter off, the tool stays listed and a call gets the rule's reason.
