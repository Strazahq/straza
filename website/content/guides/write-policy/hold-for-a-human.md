---
title: Hold a call for a person
description: The command kubectl apply waits for a holder of an approver role, and the agent runs it once after the approval.
summary: >-
  A hold is an allow that needs approval first: a rule with `mode: approve` waits for a holder
  of a named approver role. The hook denies the first call with a reference, and the same call
  passes once after the approval. A timeout, a no or an unreachable approval service ends in a
  deny.
pagetype: how-to
weight: 20
draft: false
tested:
  version: v1.1.0
  platform: Linux, against the enterprise demo stack under the enterprise profile, with the hook events fed to straza hook by hand in a Linux container enrolled as dana. The waiting row was read in the console and on the self-service page in a headless browser, and the approver decided with strazactl from her own login, which reaches the endpoint the console decides on. strazactl no longer signs in or decides, so a person now decides in the console, on the self-service page or on a phone. The request, its listing, lena's approval in the console as an administrator, the retry and the audit records ran again on 2026-12-27 on a throwaway standalone server in a Linux container at v1.0.0-2539-gbcb43a0d1
  date: 2026-09-28
applies_to: both
keywords: approve hold approver timeout confirm
who: Admin, and lena as the approver
where: Console or strazactl, and the agent's machine
steps: true
modes: [console, cli]
mode_default: console
---


A hold is an allow that needs approval first. A rule with `mode: approve` lets the call through only after someone in a named approver role says yes. The call is denied when the wait times out, when the decider says no, or when the approval service is unreachable. The agent is told that the call is waiting, where a person decides, and that it may retry the exact same call once the decision lands. Because the wait is bounded, a request nobody answers ends in a deny after minutes.

{{< diagram name="approval-hold" caption="On the gateway a held call stays open while a person decides. In a hook the first call is denied with a reference, and the retry of the same call passes once after the approval." >}}

## Before you start {.nostep}


- An administrator's console sign-in, or `strazactl` on an admin API token that holds read and write on the `identity` and `policy` areas and read on the `approvals` and `audit` areas, minted in the console as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows.
- The `local-tools` allow rule from [Your first deny]({{< relref "guides/write-policy/first-deny.md" >}}) live for your role, and an enrolled machine held by a user of that role, here `dana`.
- A person who decides, here `lena`.

## Create the approver role


Approvers are a role of kind `approver`. It carries the right to decide and never a tool, and it is the only kind a policy may name in `approve.roles` besides `straza-admin`. In a deployment fed by your identity manager, the assignment comes over SCIM instead.

{{< console >}}
{{< clicks "Roles" "New role" "Approver role" "Next: Review" "Save and publish" >}}

{{< shot name="role-new-approver" caption="New role with **Approver role** picked and the name `release-approvers`." >}}

Type `release-approvers` under Name before **Next: Review**. Then assign it to the person who decides:

{{< clicks "Roles" "release-approvers" "Assign to a user" "lena" "Assign role" >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl roles create release-approvers --kind approver --description "Decides approval requests raised under local-tools"
strazactl assign release-approvers --user lena
```
{{< /command >}}

```text
created role release-approvers (01a0e996-0900-76b1-9ad1-5224e9fc1f79)
assigned release-approvers to lena
```
{{< /cli >}}

## Write the rule


{{< console >}}
The New policy wizard writes this rule whole, one question per step:

{{< clicks "Policies" "New policy" "Needs approval" "Next: Applies to" "A role" "local-tools" "Next: Which calls" "Shell command" >}}

1. Under Command patterns, type `kubectl apply *` and press **Add**, then **Next: Who decides**.
2. Under Who decides, pick **An approver role** and `release-approvers`. Under How, pick **A hold, up to** and set 5 minutes. Type the reason under Reason the agent reads, then press **Next: Review**.
3. On Review, name the policy `kubectl-apply-hold` and press **Save and publish**, then **Publish**.

{{< shot name="policy-new-how" caption="The Who decides step, with `release-approvers` deciding and a hold of up to 5 minutes." >}}

The wizard stores the policy at priority 150, names the rule itself, and leaves the retry window at its default of 60 seconds. Later records name that rule where this page shows `hold-kubectl-apply`.
{{< /console >}}


{{< cli >}}
Save this as `kubectl-apply-hold.yaml`:

```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: kubectl-apply-hold
  description: Hold a cluster change until a release-approvers holder decides
spec:
  priority: 10
  match:
    roles: [local-tools]
  rules:
    - id: hold-kubectl-apply
      events: [tool.pre]
      tools: [shell.exec]
      command:
        allowPatterns: ["kubectl apply *"]
      effect: allow
      mode: approve
      approve:
        roles: [release-approvers]
        timeoutSeconds: 300
        retryTTLSeconds: 300
      reason: "Straza: kubectl apply needs approval before it runs"
```

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy apply -f kubectl-apply-hold.yaml
strazactl policy activate kubectl-apply-hold
```
{{< /command >}}

```text
applied kubectl-apply-hold (Off, 01a0e996-09ff-7256-b67a-5a49d2f0f2ac)
published kubectl-apply-hold, it is live now; new snapshot 0094bf062e44cc47e98b921d390041e930b728de6b540e0f37785593bb29ff38
```

`priority: 10` only orders which rule a decision is reported under when several plain allows fire, and an approval record always names the approve rule.
{{< /cli >}}

The rule allows `kubectl apply` and marks that allow as needing approval. `timeoutSeconds` bounds how long the request stays open, 90 seconds by default and at most 3600. `retryTTLSeconds` bounds how long the agent has to retry after the approval, 60 seconds by default and at most 600. Five minutes for the wait gives the approver time to reach the console. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) lists every approval window with what happens when it runs out.


Leave the approver role out and the request routes to the person behind the agent. For an agent, that is its sponsor, the accountable person your identity manager records on it. A person who runs their own agent and has no sponsor confirms the call themselves, on their enrolled phone or browser. When a person does have a sponsor, that sponsor decides. An agent with neither an approver role on the rule nor a usable sponsor is denied at request time with a reason that names the fix, because a request nobody is told about could only expire.

## Raise the request


{{< only form="cli" >}}The call comes from dana's enrolled machine, where the hook decides it.{{< /only >}}

Start a new session so the snapshot is current, then run the gated command. The hook never waits, because harnesses kill a slow hook on their own clock. Instead the server opens a pending record, and the hook answers with a deny that carries the reference, the roles that were notified and where a person decides.

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"PreToolUse","session_id":"c3f1b8d2-5e7a-4f60-9b3c-1a2d4e6f8a03","cwd":"/home/dana/work","tool_name":"Bash","tool_input":{"command":"kubectl apply -f deploy/app.yaml"}}' | straza hook --harness claude-code; echo "exit $?"
```
{{< /command >}}

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Straza: approval requested (notified roles [release-approvers]); a person decides on the self-service page (http://127.0.0.1:8420/self-service/approvals), the console, or an enrolled phone. Retry this exact call after approval (ref 01a2b6fa-0742-7699-8554-383dfdca7443)"}}
Straza: approval requested (notified roles [release-approvers]); a person decides on the self-service page (http://127.0.0.1:8420/self-service/approvals), the console, or an enrolled phone. Retry this exact call after approval (ref 01a2b6fa-0742-7699-8554-383dfdca7443)
exit 2
```


An MCP tool call through the gateway behaves differently: the gateway holds the call open and returns the result when the decision lands. The wait is capped at 120 seconds by `approval.gatewayHoldSeconds`, after which the model gets a structured pending reason and the same retry path.

## Decide


This step is lena's. The console, the self-service page and an enrolled phone decide the same record, and the first decision wins.

{{< console >}}
An approver who is also an administrator decides in the console. Approvals opens on the Waiting filter, and a row opens the request with its parameters.

{{< clicks "Approvals" "Requests" "kubectl apply -f deploy/app.yaml" "Approve" >}}

{{< shot name="approval-approve" caption="dana's `kubectl apply` request, with the optional reason beside **Deny** and **Approve**." >}}

A reason is optional, in `Reason, optional`. An approver who is no admin decides on the self-service page instead. **Approvals** there lists the calls that are theirs to decide. They answer from a browser set up once under **Devices**, which needs the role `straza-enroll-browser` or `straza-admin`. [Approve in the console]({{< relref "guides/approve/console.md" >}}) shows that screen in detail.
{{< /console >}}

{{< cli >}}
Administrators see the pending record at once. The wide view adds the redacted call preview and says exactly what an approval covers.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl approvals list --wide
```
{{< /command >}}

```text
01a2b6fa-0742-7699-8554-383dfdca7443  [pending]  dana  shell.exec: kubectl apply -f deploy/app.yaml
  roles: release-approvers   expires: in 4m59s
  parameters (preview):
    kubectl apply -f deploy/app.yaml
  preview only; this approval covers the exact call (sha256:d43b1452c5b4)
```


This listing is trimmed to dana's request. strazactl does not decide, because a decision must name the person who made it and a token is not one. lena decides in the console under **Approvals**, under **Approvals** on the self-service page, or on her phone, as the console form of this step shows.
{{< /cli >}}

## Retry the call


{{< only form="cli" >}}The retry comes from dana's machine. The records are read in either form.{{< /only >}}

Retrying the identical call now succeeds. The approval left one run of the call, keyed on the session, the rule and the call's fingerprint, so a different command, a different session or a second run of the same command raises a new request. So does the retry when you changed who the rule asks in between and it would not accept lena's approval any more.

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"PreToolUse","session_id":"c3f1b8d2-5e7a-4f60-9b3c-1a2d4e6f8a03","cwd":"/home/dana/work","tool_name":"Bash","tool_input":{"command":"kubectl apply -f deploy/app.yaml"}}' | straza hook --harness claude-code; echo "exit $?"
```
{{< /command >}}

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}
exit 0
```


The approval writes a record of its own for each phase: the request, the resolution and the retry that used it. That retry also writes its allow. The resolution names the decider and the channel, and a decision made in the console is recorded under the channel `console`.

{{< console >}}
{{< clicks "Audit" "All records" "Approvals" >}}

{{< shot name="audit-approvals" caption="**Approvals** picked above the list, with one record for each phase of dana's requests." >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --limit 30
```
{{< /command >}}

```text
#16 [dana] {"data":{"approvalId":"01a2b6fa-0742-7699-8554-383dfdca7443","lane":"hook","phase":"request","rule":"hold-kubectl-apply","set":"kubectl-apply-hold","state":"pending","summary":"shell.exec: kubectl apply -f deploy/app.yaml"},"type":"straza.audit.approval"}
#18 [dana] {"data":{"approvalId":"01a2b6fa-0742-7699-8554-383dfdca7443","channel":"console","decidedBy":"01a2b6f9-e87a-7b7d-9711-424224779e3d","lane":"hook","phase":"resolution","rule":"hold-kubectl-apply","set":"kubectl-apply-hold","state":"approved","summary":"shell.exec: kubectl apply -f deploy/app.yaml"},"type":"straza.audit.approval"}
#19 [dana] {"data":{"approvalId":"01a2b6fa-0742-7699-8554-383dfdca7443","channel":"console","consumedAt":"2026-12-27T10:09:30Z","decidedBy":"01a2b6f9-e87a-7b7d-9711-424224779e3d","lane":"hook","phase":"consumed","rule":"hold-kubectl-apply","set":"kubectl-apply-hold","state":"approved","summary":"shell.exec: kubectl apply -f deploy/app.yaml"},"type":"straza.audit.approval"}
#20 [dana] {"data":{"command":"kubectl apply -f deploy/app.yaml","effect":"allow","event":"tool.pre","reason":"Straza: approved by lena (ref 01a2b6fa-0742-7699-8554-383dfdca7443)","ruleId":"hold-kubectl-apply","setName":"kubectl-apply-hold","tool":"shell.exec"},"type":"straza.audit.tool"}
```

This listing is trimmed to the four records and to the fields that matter here.
{{< /cli >}}

## Let the requester confirm instead {.nostep}


A rule with `mode: confirm` holds the call until the person driving the session confirms it themselves. It defends against an agent's mistake and a prompt injection, and deliberately not against that person. Only the requester decides, and nobody else can, `straza-admin` included. The decider is not configurable, so the rule names no approver role.

```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: kubectl-delete-confirm
  description: The person at the session confirms a kubectl delete before it runs
spec:
  match:
    roles: [local-tools]
  rules:
    - id: confirm-kubectl-delete
      events: [tool.pre]
      tools: [shell.exec]
      command:
        allowPatterns: ["kubectl delete *"]
      effect: allow
      mode: confirm
      approve:
        timeoutSeconds: 300
      reason: "Straza: kubectl delete needs your own confirmation before it runs"
```

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy validate -f kubectl-delete-confirm.yaml
```
{{< /command >}}

{{< see >}}`kubectl-delete-confirm.yaml: PolicySet "kubectl-delete-confirm" OK (1 rules, priority 0)` and the note about roles that every validate prints.{{< /see >}}

Its `approve` block keeps the timeouts, the class and the binding of a hold. The New policy wizard has no confirm outcome, so in the console the rule goes in through Write YAML instead, and its row reads `the requester confirms first`.

When the rule fires, the hook denies the call at once with a reason that starts `Straza: this call needs the requester's confirmation, on the requester's enrolled phone, or Approvals on the self-service page`, followed by the page's address and the reference. Once the person confirms there, the agent retries. An autonomous agent has no person to confirm, so the same rule denies its call outright with `Straza: rule kubectl-delete-confirm/confirm-kubectl-delete requires the requester's confirmation; an autonomous session has no human to confirm`.

{{< fails >}}
`mode confirm may not set approve.roles (the requester is the decider)`
: Remove `roles` from the `approve` block, or use `mode: approve` for a rule that someone else decides.
{{< /fails >}}

## Hold a tool of an MCP server {.nostep}


A hold on an MCP tool is the same rule with `tools: [mcp.call]`, the server in `apps` and the tool in `toolNames.allow`, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md#gate-a-tool-in-policy" >}}) writes it. `approve.binding` decides what an approval of an MCP call covers. `call`, the default, covers the call's arguments, so any real change in them raises a new request. `binding: tool` covers the server and the tool whatever the arguments, a deliberate loosening for a frequent tool whose arguments change on every call. On a server that pins an object type, such as a repo, either binding also covers only the object the call names. [PolicySet grammar]({{< relref "reference/policyset-grammar.md" >}}) lists every key of the `approve` block.

## Undo {.nostep}


{{< console >}}
{{< clicks "Policies" "kubectl-apply-hold" "More" "Turn off" "Turn off" >}}

{{< shot name="policy-turn-off" caption="The question that turns kubectl-apply-hold off, which says what stops applying." >}}

A request that is still waiting is denied with **Deny** in its request, which is final for that request. The same call in the same session is then refused, without a new request, until the request's decision window ends.
{{< /console >}}

{{< cli >}}
`strazactl policy deactivate kubectl-apply-hold` turns the set off and compiles the snapshot again. A request that is still pending is denied in the console under **Approvals**, which is final for that request.
{{< /cli >}}

## Limits {.nostep}


Five limits apply before the first real use:

- On a rule that names roles, the requester never decides their own request unless the rule says `selfApproval: true`, and an autonomous agent never gets that right whatever the rule says.
- An AI agent never decides anything, even if an approver role was assigned to it by mistake.
- A person who may decide their own request decides it on their enrolled phone, or on the self-service page in a browser set up to approve, because those sign the decision with the device's own key. The console refuses it and says where to go, unless the operator set `approval.unsignedOwnDecisions` to true in the server config and accepted that an agent on the person's machine can then approve its own calls.
- A session that a coding harness checked in never decides a request for anybody.
- An approve rule only ever marks an allow. A deny from any set still wins, so a command that another set denies is denied, and no request opens.

## Next {.nostep}

When the wait should be a day rather than minutes, use a [ticket]({{< relref "guides/write-policy/tickets.md" >}}).
