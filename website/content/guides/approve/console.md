---
title: Approve in the console
description: You approve a held call from the console, and the agent's retry runs on your decision. strazactl lists the requests and reads the decisions.
summary: >-
  An admin decides held calls in the Approvals area of the console, where every call that a
  `mode: approve` rule holds waits. An approval lets the held gateway call run, or the agent's
  identical retry run once, and an unanswered request expires into a deny. strazactl lists
  requests and reads decisions, and never decides.
pagetype: how-to
weight: 10
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: The CLI form on a throwaway standalone server in a Linux container, where the admin decided a hook hold and a ticket that dana's machine raised and revoked the session that asked. Those decisions came from strazactl, which no longer decides. The console form and the gateway retry were walked in headless Chromium against the demo stack on v1.1.0 on 2026-09-28 and not again, because deciding there writes to the shared stack. That walk's held call was the agent joe's gateway call to demo-tools get-sum, and the denied one his get-env ticket. The console's browser sign-in was written from the code on 2026-10-22 and not walked. The session's page was rewritten from the code on 2026-11-15 and not walked. The sign-in card, the row and the window of a request were rewritten from the code on 2026-12-27 and not walked
  date: 2026-10-06
  except: the console's browser sign-in, the row and the window of a request and the session's page, written from the code and not walked
applies_to: both
keywords: console approve hold retry
who: Admin
where: Console or strazactl
steps: true
modes: [console, cli]
mode_default: console
---


You decide the calls a policy holds for a person, as an admin, in the console. `strazactl` lists the requests and reads the decisions, and it does not decide, because it runs on an admin API token, which is not a person, and a decision must name the person who made it. Every call a `mode: approve` rule holds waits on the Requests tab of the Approvals area, whatever other channels the deployment has.

A gateway call that is still open runs the moment you approve. If it has ended, the agent's identical retry runs once instead. An unanswered request expires into a deny.

{{< diagram name="approval-hold" caption="A held gateway call goes on the moment a person approves. In a hook the first call is denied with a reference, and the retry of the same call passes once after the approval." >}}

## Before you start {.nostep}


- An account with `straza-admin`, or a delegated admin role that covers the approvals area. Only a person signs in here. An AI agent is refused on every admin route, whatever roles it holds.
- A pending request, such as the one [Hold a call for a person]({{< relref "guides/write-policy/hold-for-a-human.md" >}}) raises.

Admin standing is what opens the area, and the rule that held the call is what names the decider, so the two are separate questions. The role that one MCP server names opens that server alone and never the approvals area, so a server admin cannot decide here.


A person who is not an admin decides on the self-service page at `/self-service/approvals`, the address every pending reason names. [Approve in the browser]({{< relref "guides/approve/browser.md" >}}) shows that path, where each decision is signed by a key that stays in the person's browser.

## Sign in

{{< console >}}

Open the console at your server's address, `http://localhost:8420/console/` on the demo stack, and press **Sign in**. The address without `/console/` leads there too.

Your identity provider opens in the same tab, or Straza's own sign-in page on a standalone host. Sign in there, and the tab comes back to the page you started on. A person with no admin role lands on the self-service page. When the browser is still signed in at the provider, it can send you straight back without asking for your password.

{{< shot name="signin" caption="The console's sign-in card on a standalone server." >}}

{{< see >}}The console lands on Overview, or on the first area your admin role opens.{{< /see >}}


Your session token lives in this tab only, so a closed tab means a fresh sign-in. The self-service page reads the same per-tab key, which lets a sign-in on one of them resume on the other.
{{< /console >}}

{{< cli >}}

strazactl has no sign-in of its own. It runs on an admin API token that a person mints in the console under **Settings**, **API tokens**, as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows. For this page the token needs `approvals:read`, `audit:read` and `sessions:write`, and 30 days is the lifetime to pick. Hand it to strazactl in your terminal:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
export STRAZA_SERVER=http://localhost:8420
read -rs STRAZA_API_TOKEN && export STRAZA_API_TOKEN
```
{{< /command >}}

`read -rs` reads the token you paste without showing it and keeps it out of the shell history. Never put the token where an agent runs as you, such as a shell profile or a file an agent can read, because whoever holds it acts with its scope until it expires or is revoked.
{{< /cli >}}

## Find the request

{{< console >}}

{{< clicks "Approvals" "Requests" "Waiting" >}}

{{< shot name="approvals-waiting" caption="The Waiting filter with dana's held `kubectl apply`, marked `yours`, and the time left." >}}

The Requests label carries the number of requests that wait. Above the table sit the filters `Waiting`, `Decided` and `All`, a search box that reads `Search who asked, calls, policy rules`, and a count of what is shown. With two requests waiting in the example, that count read `2 requests wait, 2 yours to decide`.


Each row has five columns: Asked, Who asked, Call, Who decides and State.


- Who asked names the requester, `joe-java-developer-agent`, with the id of the session that made the call below the name.
- Call carries the MCP server `demo-tools` in a chip of its own, with the tool name beside it.
- The badge `yours` marks a row this account may decide.
- State says what the agent does while it waits, with the time left. `Agent blocked` on a gateway call says the gateway held it for your answer. The call stays open for 120 seconds at most, unless `approval.gatewayHoldSeconds` changes that, and the request can wait longer. A hold the hook raised reads `runs on the agent's retry, after a yes`. `Agent carries on` marks a request the agent was told to come back for, a ticket, and its row reads `runs later, after a yes` under the chip. [Tickets]({{< relref "guides/write-policy/tickets.md" >}}) raises one.

**Review** ends a row you may decide, in a last column that carries no header.
{{< /console >}}

{{< cli >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl approvals list
```
{{< /command >}}

The list prints one row per pending request, a held call and a ticket alike, under the columns `ID`, `STATE`, `REQUESTER`, `SUMMARY`, `ROLES`, `EXPIRES` and `DECIDED BY`. `ROLES` names the roles whose holders may decide the request. Copy the id of the request you mean.
{{< /cli >}}

## Read the request

{{< console >}}

Press **Review** or select the row, and the request opens in a window titled with the server and the tool, such as `demo-tools · get-sum`, or with `Run a command`. Under the title stand the agent that asks, `Agent blocked` or `Agent carries on`, and the time left. While the agent is blocked, a meter under them drains with the time.

{{< shot name="approval-request" caption="The window of a request, with the agent that is blocked, the time left, the command and what a yes covers." >}}


The window reads in the order of the decision:

- The agent's reason comes first, with the chip `unverified`, because nobody checked the agent's words. Without one it reads `The agent gave no reason.`
- A table shows what the agent passed to the tool as the server stored it, one row for each value, and a command stands in a box of its own. Secrets are redacted, and the preview is cut at 2 KiB, or at 4 KiB for a call that sends files. A tool call with arguments over that size keeps its short values whole and shortens the long ones around a mark such as `...[3162 bytes elided]...`. A command and arguments that cannot be shortened that way are cut in the middle and shown as text. In both cases the chip `cut` stands above, and a line such as `Cut from 5256 bytes.` below.
- The foot says what a yes covers, `Approving covers this exact call once`. A rule that binds the tool alone covers `this tool, any parameters`. The help icon beside it says when the call runs, such as `The call runs once: now if the agent still waits, else when the agent sends it again.`


The names and the values in the table are the agent's, so the table shows what it adds itself in a look of its own:

- The values of a nested object stand under a heading with the path to it, such as `body › operations 2 of 3 › create`. Here `2 of 3` counts the entries of a list.
- A list of plain values is one row, with one value under the other. An empty object or list reads `empty`, in italics.
- Numbers, `true`, `false` and `null` stand as sent, in the font of code. The text "false" stands in the font of text.
- A name that holds a space or a `›` stands in quotes, so no name passes for a heading or a count.
- A character that draws nothing, such as the joiner inside some emoji, stands in a value as its escape, `\u200D`, in a color of its own. So does an icon that only one font knows, such as the Apple logo.

Arguments that the table cannot show whole stand as text, with their spaces and line breaks. A name given twice or a hidden character in a name does that. A call without arguments reads `This call has no parameters.`


**Details**, at the end of the body, is folded. It opens the record: who can decide, such as `You, as joe-java-developer-agent's sponsor. Nobody else.`, what each answer does, when and how the request came in, until when it can be answered, the policy rule, the session and who asked. The policy and the session carry links into their areas. **JSON and hash**, the last row, shows the same arguments as JSON with the fingerprint the approval binds.

A request you may decide shows **Reason, optional**, **Deny** and **Approve** at the foot.
{{< /console >}}

{{< cli >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl approvals list --wide
```
{{< /command >}}

`--wide` prints each request as a block instead of a row. The block adds the redacted call preview under `parameters (preview):`, the agent's reason under `stated reason (unverified):`, and the line that says what an approval covers.
{{< /cli >}}

## Decide

{{< console >}}

{{< clicks "Approve" >}}

Type your own words in **Reason, optional**, plain text up to 500 bytes, which is 500 characters without accents or emoji, and press **Approve** at the foot of the request.

{{< shot name="approval-approve" caption="The request of dana's `kubectl apply`, with the optional reason beside **Deny** and **Approve**." >}}

{{< see >}}A toast says `Approved. get-sum runs once for joe-java-developer-agent: now if the agent still waits, else when the agent sends it again.`, and the row leaves the Waiting filter.{{< /see >}}

![Replay: an agent's MCP call waits on a hold while its sponsor approves it in the console's Approvals area, and then the held call runs](../../../static/replays/approval-flow.png)


**Deny** decides the same way, and on the example's ticket it said `Denied. joe-java-developer-agent is told get-env was denied.` When you typed a reason, the agent reads it with the denial. Once every request is decided, Waiting reads `No request waits.`
{{< /console >}}

{{< cli >}}

strazactl does not decide. Decide in the console as its form of this step shows, on the self-service page, or on your phone. `strazactl approvals list` names the same places.
{{< /cli >}}


A decision in the console goes through the admin endpoint, and the record names the channel `console`.


The server checks every decision when it arrives, whatever surface sent it:

- The request must still be pending and inside its window.
- You must be a decider it names at that moment. By default that is the person behind the agent, or a holder of one of the approver roles the rule names.
- A decision on your own request counts only from an enrolled phone or browser, never from the console, unless the operator sets `approval.unsignedOwnDecisions`. When approver roles carry your own request, the rule must also set `selfApproval`.
- An AI agent is refused whatever roles it was given.

Repeating a verdict that already landed changes nothing. The opposite verdict on a resolved request is refused.


{{< fails >}}
`This is your own request.`
: The console does not decide a request you raised. Confirm it on your enrolled phone, or in a browser set up to approve on the self-service page, as [Approve in the browser]({{< relref "guides/approve/browser.md" >}}) shows.

`The call was denied. The agent can ask again.`
: The request's window ran out before your answer landed. The agent's next try raises a new request.

`This request is no longer yours to decide:` followed by the server's reason
: The server checked again and no longer counts you as a decider of this request. The reason after the colon says why.

`<call> for <requester> was already approved by <person> from <channel> <time>.`
: The request was approved before your Deny landed. If the call has not run yet, follow Undo. Approve on a denied request reads `was already denied`.
{{< /fails >}}

## See the decision

{{< console >}}

{{< clicks "Approvals" "Requests" "Decided" >}}

{{< shot name="approvals-decided" caption="The Decided filter, where each request shows its state, who decided, from where and in what words." >}}

The row keeps the state word and adds who decided it, from where and in what words. The request above then read `approved` over `by alice from the console, 8 s ago · “Expected call from the build job”`. Opening that row shows `approved` under the title and who decided at the foot. **Details** adds who decided and when, their reason and what the decision was signed with.


The row **Signed with** names the console session, because a decision made here is carried by the session that made it. A decision from an enrolled phone or browser is signed by that device's own key, and the row then names the device.
{{< /console >}}

{{< cli >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl approvals list --state all
```
{{< /command >}}

The `DECIDED BY` column names the person who decided each request. `--state` also takes `approved`, `denied` or `expired`.
{{< /cli >}}

## Watch the retry


An approval covers one run. A held call that is still open uses it, and the next identical call asks again. If the call ended first, as every hook hold does, the agent's identical retry from that session runs within the rule's `retryTTLSeconds`. A ticket's approval works from any session of that user, within `grantTTLSeconds`. The demo stack's rule sets `timeoutSeconds: 120` and `retryTTLSeconds: 120`. That is two minutes to decide, and then two minutes for the agent to use the approval. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) lists the defaults and limits of both settings.

In the example, joe's client had stopped waiting when a second request for the same call was approved the same way. The next identical call from that session came back with the tool's own answer.

```json
{"jsonrpc":"2.0","id":9,"result":{"content":[{"type":"text","text":"The sum of 2 and 40 is 42."}]}}
```

## Read the record

{{< console >}}

{{< clicks "Audit" "Kind of record" "Approvals" >}}

{{< shot name="audit-approvals" caption="**Approvals** under **Kind of record**, with one record for each phase of a request." >}}
{{< /console >}}

{{< cli >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --type straza.audit.approval
```
{{< /command >}}
{{< /cli >}}


The approval leaves three audit records: the `request` phase written when it opens, the `resolution` phase written when it is decided, and the `consumed` phase written when the approved call runs. This is the resolution record of the call above, as the audit API returned it.

```json
{
  "approvalId": "01a0e9b5-34ff-755a-a64b-0539a6338197",
  "channel": "console",
  "decidedBy": "01a0e97b-b571-723c-ae36-fcebb51ac719",
  "decidedReason": "Expected call from the build job",
  "lane": "gateway",
  "phase": "resolution",
  "rule": "demo-tools-get-sum-approve",
  "session": "01a0e9b2-cc62-7c79-85e7-f950c4729e29",
  "set": "demo-tools-sandbox-access",
  "state": "approved",
  "summary": "mcp.call demo-tools:get-sum",
  "user": "01a0e97b-cc2e-7555-926b-25954f31e3dc"
}
```


The retry lands as a record of its own, a `straza.audit.mcp` event with `"effect": "allow"`, next to the record of the first call the rule held. That record carries no approval id, because the decision was made once, on the request above. When the retried call ends, its outcome record follows, with the event `tool.post` and the id of the retry's record in `call`.

## Undo {.nostep}


A decision cannot be taken back. An unused approval lapses, and a denial stands. If you approved a hold in error and the retry has not run yet, revoke the session that asked. An approved ticket belongs to the user and not to the session, so a new session of the same user can still use it within the grant window. Lock the user to stop that.

{{< console >}}

Open **Sessions**, open the session that asked, and press **Revoke session** on its page. The dialog says what that costs before you confirm it.

```text
Revoke this session?
Every agent action in this session is denied within seconds.
joe-java-developer-agent can start a new session. To keep
joe-java-developer-agent out, lock the user or revoke the device.
                                                    Cancel   Revoke session
```
{{< /console >}}

{{< cli >}}

The resolution record names the session under `session`.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl sessions revoke <session-id>
```
{{< /command >}}
{{< /cli >}}

## Next {.nostep}

- [Approve in the browser]({{< relref "guides/approve/browser.md" >}}) lets a person who is not an admin decide from the self-service page.
- [Approve on a phone]({{< relref "guides/approve/phone.md" >}}) adds a phone that signs each decision with its own key.
- [Slack]({{< relref "guides/approve/slack.md" >}}) posts each held call to a channel with Approve and Deny buttons.
- [Approvals]({{< relref "concepts/approvals-model.md" >}}) explains who may decide which request.
