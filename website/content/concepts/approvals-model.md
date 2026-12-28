---
title: Approvals
seo_title: "Approval model: deciders, holds and retries"
description: Who decides a call that a rule holds, where they decide it, how long it waits, and what the agent meets in a hook and at the gateway.
pagetype: explanation
weight: 40
draft: false
summary: >-
  An approval is a person's yes or no on a call that a rule holds. The deciders are holders of an approver role the rule names, or else the agent's sponsor. They decide in the console, a browser, a phone or Slack. An AI agent never decides. A no, a timeout or an unreachable service ends in a deny.
noun: approval
keywords: approval approve hold ticket confirm approver sponsor decider timeout retry phone slack self-service
---


An approval is a [person's]({{< relref "concepts/identities.md" >}}) yes or no on a held call. Some actions, such as a deploy or a write to a production database, are safe only when a person meant them. A deny would stop that work, and an allow would leave the choice to the model. A [policy]({{< relref "concepts/policy-model.md" >}}) rule with the mode approve holds such a call until a person decides, and Straza tells the people who may decide it.

{{< diagram name="approval-hold" caption="On the gateway a held call stays open while a person decides. In a hook the first call is denied with a reference, and the retry of the same call passes once after the approval." >}}

## Who decides


Rules name their deciders: approver roles, the sponsor, or both. An approver role is a kind of [role]({{< relref "concepts/roles-and-access.md" >}}) that carries the right to decide and never a tool. The sponsor is the person accountable for the [agent]({{< relref "concepts/identities.md" >}}) that made the call. A rule that names nobody goes to the sponsor. [Your IGA]({{< relref "evaluate/identity-and-your-iga.md" >}}), or an admin on standalone, sets each sponsor and assigns the approver roles.


| | an invented wiki server | postgres, adaptive-pg-mcp |
|---|---|---|
| The held call | `page_edit` | `execute_sql`, free SQL that changes rows |
| Who decides | holders of an approver role the rule names | the sponsor of the agent that called |
| How long it waits | 90 seconds, the default | 120 seconds, set on the rule |
| What a yes covers | that call, with its arguments, on that space | that statement on that database |


When a rule goes to the sponsor and the requester is a person with no sponsor, that person decides their own request. A person with a sponsor waits for that sponsor.

When the rule names no approver role and the agent's sponsor is missing, inactive, locked or not a person, Straza denies the call at once, because a request nobody is told about could only expire. The reason gives the cause and the fix. If the rule also sets `selfApproval`, which lets an approver decide their own request, the administrators decide instead, except for an autonomous session.


Some limits apply to every rule:

- Straza reads the decider's roles at the moment of the decision, so a role removed before then does not count.
- A requester decides their own request only in the first case above, on a confirm rule or with `selfApproval`. An autonomous agent never does.
- An AI agent or a service account never decides, even when it was assigned an approver role by mistake.
- A session that a coding tool checked in decides nothing, because the agent inside that tool holds the session.

A person decides their own request on an enrolled phone or browser, which signs the decision. The console refuses such a decision by default, because an agent on the same machine can reach the console too. The signature proves which device decided, but not that the person acted, as [the security model]({{< relref "security/security-model.md#an-agent-that-holds-its-persons-sign-in-can-still-enroll-an-approval-device-in-some-cases" >}}) explains.

## Where they decide


Each place below decides the same request, and the first decision wins.

- In the console, an admin among the deciders sees the request under **Approvals**, with no setup.
- On the self-service page, a person who is not an admin decides from a browser they set up once, which signs each decision with a key it keeps.
- On a phone, the Straza approver app gets a push notification that carries only a reference. The app fetches the request and signs the decision with the phone's key.
- Slack shows a card in a channel you configure, and Straza checks the signature of every button press. The agent's justification goes there only if you turn that on.

An admin API token cannot decide, because a decision must name the person who made it. [Approve a request]({{< relref "guides/approve/_index.md" >}}) sets up each place.

## The hook path and the gateway path


What the agent meets depends on where Straza checks the call.

| | In a hook, a local tool | At the gateway, a tool of an MCP server |
|---|---|---|
| The first call | Denied at once, with a reference and where a person decides | Stays open while the person decides |
| After a yes | The identical retry runs once, within 60 seconds by default | The call goes on to the server |
| If nobody decides in time | The request expires, and a retry opens a new one | The call is denied when the window ends |
| A window over 120 seconds | No difference | After 120 seconds the call answers that it is still pending, with the time left |

A coding tool stops a hook after its own timeout, so a hook never waits. A gateway call held past its client's deadline looks like a network timeout, and a model that meets one can invent the tool's output. The gateway therefore holds a call only up to a limit, the hold cap, and then answers with the reference. The agent waits with a built-in tool or sends the call again.


On the gateway, a held tool gains a required justification field, where the agent states why it needs the call. The person reads that statement on the request. Straza records it as the agent's own words, unchecked, and removes it from the arguments before they reach the audit record or the MCP server.

## How long a request waits


A hold fits a decision that a person makes within minutes. Its request stays open for 90 seconds by default, and a rule can set up to an hour.

A ticket fits a decision that takes hours or days, such as a deploy that waits for a change board. It never holds a call. The first call is denied with a ticket reference, and the person has 24 hours to decide by default, up to 30 days. An approved ticket becomes a grant. One later call of the same requester can use it from any session, within an hour by default.

Every 15 seconds Straza marks each request past its window as expired, and a call that still waits on it is denied. A hold or a ticket that a person denied stays denied for the rest of its window, so asking again does not reach the deciders. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) lists every window.

## What one approval covers


An approval covers a single call. It is tied to the session, the rule and a fingerprint of the call, so another command, another session or a second run needs a new approval. A ticket's grant follows the requester instead of the session.

For a tool of an MCP server the fingerprint covers the tool and its exact arguments. A rule can loosen that to the tool alone, for a harmless tool whose arguments change on every call. For a harness tool Straza does not classify, the fingerprint covers the tool's name and its exact arguments, and a rule cannot loosen that. The person who decides sees those arguments on the request, redacted and cut to a size limit like an MCP call's.

Every phase leaves an [audit]({{< relref "concepts/evidence.md" >}}) record: the request, the decision with who made it and where, and each call that used it.

{{< details summary="When you edit the rule after a request" >}}

An approval counts only while its rule still accepts who gave it. Say a rule asks the role `dev-leads`, a dev lead approves a ticket, and you then change the rule to ask the role `security`. The ticket stays unused, and the next call asks `security`.

| Your edit | An approval given before it |
|---|---|
| You add an approver to a rule that names a role | Still counts |
| You add an approver to a rule that names no role | Counts if the new rule lets the person who gave it decide. A first role replaces the default sponsor |
| You remove one of several roles | Counts if the person who gave it holds a role the rule still names |
| You change the approvers to a role that person does not hold | Stays unused |
| You change the rule to confirm | Still counts |
| You change the rule from confirm to an approver | Stays unused, unless the new rule lets the requester decide too |
| You take `selfApproval` away | Stays unused if the requester gave it |
| You turn a hold into a ticket, or a ticket into a hold | Stays unused. A call that still waits on the hold runs when it is approved |
| You disable, lock or delete the person who gave it | Stays unused, whatever the rule asks. It counts again when you enable or unlock that person before its time ends |
| The requester gets another sponsor | Stays unused if the former sponsor gave it, unless that person holds a role the rule names |

A requester without a sponsor decides when the rule asks only the sponsor, as a rule with an empty `approve` block does. A requester who holds one of the rule's roles decides when the rule also sets `selfApproval`.

If the rule did not change, an approval still counts when the person who gave it has lost the role since. That also holds for a rule that asks a role and the sponsor, even when the requester has another sponsor by now. If you take the sponsor out of that rule, the person who approved must hold the role now. If a person without a sponsor approved their own ticket and a directory sync then gives them a sponsor, the ticket stays unused and the next call asks the sponsor.

Straza also checks an open request when the agent sends the call again. It closes the request as expired, and opens a new one for the people the rule asks now, in three cases:

- An approval of it would not count under the changed rule.
- The requester has another sponsor than the one it asks.
- Only the requester decides under the rule now.

If only the sponsor can decide the open request, and that account is disabled, locked or deleted, the call is denied with the cause and the fix. The request stays open for a sponsor who comes back. With `selfApproval` and no role on the rule, the administrators get a new request instead.

A denial still blocks the call until its window ends, whoever the approvers are by then. An approval given before that denial never runs the call, even if you put the old rule back.
{{< /details >}}

## Confirm: the requester decides


A rule with the mode confirm lets only the requester confirm the call. A confirmation says that the person behind the session meant the call, and nobody else can say that for them, not even an admin. It protects against an agent's mistake and a prompt injection, but not against that person. An autonomous session has no person behind it, so Straza denies its call at once.

{{< details summary="What the agent reads on a confirm rule" >}}

In a hook, the first call is denied with this sentence, where the address is your server's self-service page and the reference is the request's id:

```text
Straza: this call needs the requester's confirmation, on the requester's enrolled phone, or Approvals on the self-service page (…/self-service/approvals) in a browser set up to approve; retry after it is confirmed (ref …)
```

When the session can see the built-in await tool, the end reads `wait for it with the straza__approval_await tool, then retry (ref …)` instead. When the deployment lets people decide their own requests without a signature, the places read `the self-service page (…/self-service/approvals), the console, or an enrolled phone`. The retry that runs after the confirmation carries the reason `Straza: confirmed by`, then the person's name and the reference.

An autonomous session meets this deny at once, with the names of the PolicySet and the rule in place of the dots:

```text
Straza: rule …/… requires the requester's confirmation; an autonomous session has no human to confirm
```
{{< /details >}}

{{< details summary="What an expert needs here" >}}

When a person approves a hold within its window, the server stores one run of that call and its deadline in one step. The run is tied to the session, the rule and the call's fingerprint. A held call that wakes, or a retry that matches, uses it up, on any replica. A waiting gateway call wakes on the broadcast that a request was decided or closed, or on its own timer. If it misses the broadcast, it reads the decision when the timer ends, so an approved call still runs.


Before it asks anyone, the gateway checks the call's arguments, without the justification, against the input schema the MCP server published. Arguments that break it go back to the agent as an error to fix, and no request opens. A call goes on to approval unchecked in these cases:

- The check cannot read the schema, or the schema is over 128 KiB.
- References in the schema lead past a fixed depth or size, as they do when it refers back to itself, like a tree.
- A reference points anywhere but inside the same schema. The check follows one such as `#/$defs/repo`.
- The schema uses a `pattern`, `patternProperties`, `$id` or `$anchor` keyword.
- The arguments are too large to check against the schema.
- Four other checks are already running.

These bounds keep a hostile MCP server from stalling or stopping strazad through the check.

Straza keeps at most 4 KiB of the justification and of the request's summary. After a cut it adds the full length.


In a hook, the retry that runs on a hold's approval carries the reason `Straza: approved by`, then the decider's name and the reference. A later identical call asks again.


The hold cap is a strazad setting, 120 seconds by default, and it never extends a rule's window. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) lists it. If your clients give up sooner, such as the Python kit at 30 seconds or common MCP clients at 30 to 60 seconds, set it below their deadline. A lower cap means one more round trip when an approver is slow.


Three built-in gateway tools let an agent request a ticket for a described call, read its state and wait for it. The request tool decides the described call as the real call would be decided, so it cannot reopen a denied call inside its window. No tool can decide a request. A ticket's grant is a stored row that the server uses up, so an offline client can never use it.


The `approve.notify` list of a rule narrows which places announce its requests. A request keeps the list its rule had when the request opened. Every place can still decide. If a rule sets `selfApproval` and names no role or sponsor, only a holder of `straza-admin` decides, and the requester may be one. In an autonomous session the sponsor decides instead.


The record of a decision names the decider, the place they used and the reason they typed, at most 500 bytes. Straza keeps decided and expired requests for 30 days by default, and once an hour deletes older ones.
{{< /details >}}

{{< next "concepts/drafts.md" >}}
