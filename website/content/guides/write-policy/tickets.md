---
title: Tickets
description: The command terraform apply needs a ticket, an approver grants it once, and a later session runs it once.
summary: >-
  A ticket is an approval that outlives the moment it was asked for: a person has a day to
  decide, and nothing waits meanwhile. An approval leaves a single-use grant that one later
  matching call consumes, from the same session or a new one. A denied ticket keeps the call
  denied until its window closes.
pagetype: how-to
weight: 30
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server in a Linux container, with the admin steps on an admin API token, the hook events fed to straza hook by hand on a machine enrolled as dana, and lena deciding with strazactl from her own login. strazactl no longer signs in or decides, so lena now decides in the console, on the self-service page or on her phone. The console form was not walked in a browser, and its words were read at source
  except: lena's decisions in the console, which replaced the strazactl ones of the walk, and the console form, read at source
  date: 2026-10-06
applies_to: both
keywords: ticket grant consume window
who: Admin, and lena as the approver
where: Console or strazactl, and the agent's machine
steps: true
modes: [console, cli]
mode_default: console
---


A ticket is an approval that outlives the moment it was asked for. The agent's call raises a request that a person has a day to decide, and an approval leaves behind a grant the agent consumes with one later matching call, from the same session or a fresh one. Nothing waits while the person thinks, and the grant is single-use, so a second run asks again. A denied ticket keeps the call denied until its window closes, so a denial cannot be retried away.

## Before you start {.nostep}


- The approver role `release-approvers` from [Hold a call for a person]({{< relref "guides/write-policy/hold-for-a-human.md" >}}), held by lena.
- The `local-tools` allow rule from [Your first deny]({{< relref "guides/write-policy/first-deny.md" >}}), live for your role, and a machine enrolled as dana.
- A place where lena decides: the console under **Approvals** when she holds an admin role that covers it, otherwise the Requests tab of the self-service page or her phone.

## Write the rule


{{< console >}}
{{< clicks "Policies" "New policy" "Needs approval" "Next: Applies to" "A role" "local-tools" "Next: Which calls" "Shell command" >}}

1. Under Command patterns, type `terraform apply*` and press **Add**, then **Next: Who decides**.
2. Under Who decides, pick **An approver role** and `release-approvers`. Under How, pick **A ticket, granted within**. The windows start at 1 day for the decision and 1 hour for the run. Type the reason, then press **Next: Review**.
3. On Review, name the policy `deploy-ticket` and press **Save and publish**, then **Publish**.

{{< shot name="policy-new-ticket" caption="The Who decides step with **A ticket, granted within** picked, 1 day to decide and 1 hour to run." >}}
{{< /console >}}


{{< cli >}}
Save this as `deploy-ticket.yaml`:

```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: deploy-ticket
  description: Gate terraform apply behind a day-scale ticket a release-approvers holder grants once
spec:
  priority: 10
  match:
    roles: [local-tools]
  rules:
    - id: ticket-terraform-apply
      events: [tool.pre]
      tools: [shell.exec]
      command:
        allowPatterns: ["terraform apply*"]
      effect: allow
      mode: approve
      approve:
        class: ticket
        roles: [release-approvers]
        ticketTTLSeconds: 86400
        grantTTLSeconds: 3600
      reason: "Straza: terraform apply needs an approval ticket"
```

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy apply -f deploy-ticket.yaml
strazactl policy activate deploy-ticket
```
{{< /command >}}

```text
applied deploy-ticket (Off, 01a1130c-776e-7655-b074-46dca59f8915)
published deploy-ticket, it is live now; new snapshot 79e36f8967f7a06b60cf226f46f69bfd77367babad85ef8cadc6c786d9aee19e
```
{{< /cli >}}

`class: ticket` replaces the blocking wait with two clocks. `ticketTTLSeconds` is the decision window, 24 hours by default and at most 30 days. `grantTTLSeconds` is how long an approved grant stays consumable after the decision, one hour by default and at most 24 hours. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) lists both beside the other approval windows. The hold knobs `timeoutSeconds` and `retryTTLSeconds` are rejected under this class, because a ticket never blocks.

The grant binds the exact call and the id of the rule that asked for it. If an argument changes after approval, even a nonce or a timestamp, the call makes a new request. A file, web fetch or subagent call must keep the same tool, the same path or address and the same content or prompt. A ticket for a write of `x.txt` does not run a write of `y.txt`. For a Python kit call, or a call whose harness sent no input, only the tool and the path count.

The rule's id counts too. If a rule with another id gates the identical call, that rule opens its own ticket. A rule with the same id in another policy set shares the ticket.

## Raise the ticket


{{< only form="cli" >}}The call comes from dana's enrolled machine.{{< /only >}}

In a new session, run the gated command. The hook answers at once with a deny that names the ticket, the decision window and where a person decides. The agent is told to retry this exact call after approval.

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"SessionStart","session_id":"d4a2c9e1-3b7f-4e58-a6c0-2f8b1d3e5a04","cwd":"/home/dana/work","source":"startup"}' | straza hook --harness claude-code >/dev/null
printf %s '{"hook_event_name":"PreToolUse","session_id":"d4a2c9e1-3b7f-4e58-a6c0-2f8b1d3e5a04","cwd":"/home/dana/work","tool_name":"Bash","tool_input":{"command":"terraform apply -auto-approve"}}' | straza hook --harness claude-code; echo "exit $?"
```
{{< /command >}}

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"Straza: approval ticket 01a1130c-7854-7176-a31c-5b737b0361fa is pending. A person decides within 24 hours, on the self-service page (http://127.0.0.1:8420/self-service/), the console, or an enrolled phone. Retry this exact call after approval; it fails if denied or expired."}}
Straza: approval ticket 01a1130c-7854-7176-a31c-5b737b0361fa is pending. A person decides within 24 hours, on the self-service page (http://127.0.0.1:8420/self-service/), the console, or an enrolled phone. Retry this exact call after approval; it fails if denied or expired.
exit 2
```

## Find the ticket


A ticket is a pending approval like any other, with no tab of its own.

{{< console >}}
{{< clicks "Approvals" "Requests" >}}

{{< shot name="approvals-ticket" caption="dana's `terraform apply` waiting as a ticket, with `runs later, after a yes` under the chip." >}}

The ticket is one row of the queue. Its State cell follows the ticket: while it waits, the chip reads `ticket` where a hold's reads `hold`, then `approved` while the grant window is open, `used` once a call has cashed it, `denied` when the approver said no, and `expired` when nobody decided in the window or the grant closed unused.
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl approvals list
```
{{< /command >}}

```table
ID                                    STATE    REQUESTER  SUMMARY                                    ROLES              EXPIRES       DECIDED BY
01a1130c-7854-7176-a31c-5b737b0361fa  pending  dana       shell.exec: terraform apply -auto-approve  release-approvers  in 23h59m59s
```
{{< /cli >}}


When the approver has a phone enrolled, Straza sends the request to the phone when the ticket is raised and once more two hours before it lapses undecided (`approval.push.ticketReminderBefore`). The reminder replaces the first notification on the phone instead of adding one, and one server sends it even when several replicas run.

## Approve it


This step is lena's. The reason is optional, at most 500 bytes of plain text, and it is recorded on the request and in the audit log as the answer to why this was allowed.

{{< console >}}
{{< clicks "Approvals" "Requests" "terraform apply -auto-approve" "Approve" >}}

The row opens the request. Type the reason under `Reason, optional`, then press **Approve** in it.
{{< /console >}}

{{< cli >}}
strazactl does not decide, because a decision must name the person who made it and a token is not one. lena approves in the console under **Approvals**, on the Requests tab of the self-service page, or on her phone, as the console form of this step shows, and types the reason there.
{{< /cli >}}

## Consume the grant


{{< only form="cli" >}}The call comes from dana's enrolled machine.{{< /only >}}

The grant follows the person, the exact call and the rule's id, so a fresh session can cash it. An approved grant must be consumed inside its grant window. Start a new session and run the same command. It is allowed, and the audit record says which ticket was consumed.

{{< command terminal="dana's machine" purpose="client" >}}
```sh
printf %s '{"hook_event_name":"SessionStart","session_id":"e5b3d0f2-4c80-4f69-b7d1-3a9c2e4f6b05","cwd":"/home/dana/work","source":"startup"}' | straza hook --harness claude-code >/dev/null
printf %s '{"hook_event_name":"PreToolUse","session_id":"e5b3d0f2-4c80-4f69-b7d1-3a9c2e4f6b05","cwd":"/home/dana/work","tool_name":"Bash","tool_input":{"command":"terraform apply -auto-approve"}}' | straza hook --harness claude-code; echo "exit $?"
```
{{< /command >}}

```text
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow"}}
exit 0
```


Run it a second time and a new ticket opens, because the grant was single-use. One approval buys one run. The hook's reason, trimmed to its line:

```text
Straza: approval ticket 01a1130c-95b0-7716-8150-a521bffdfa95 is pending. A person decides within 24 hours, on the self-service page (http://127.0.0.1:8420/self-service/), the console, or an enrolled phone. Retry this exact call after approval; it fails if denied or expired.
```

## Deny the second ticket


Next, the approver denies the second ticket. The next identical call is denied with a reason that names the decider and how long the call stays denied, and no new ticket opens until that window closes.

{{< console >}}
{{< clicks "Approvals" "Requests" "terraform apply -auto-approve" "Deny" >}}
{{< /console >}}

{{< cli >}}
lena denies it where she approved the first, in the console, on the self-service page or on her phone, as the console form of this step shows.
{{< /cli >}}

After the denial, the hook answers the same `terraform apply -auto-approve` call with:

```text
Straza: ticket 01a1130c-95b0-7716-8150-a521bffdfa95 was denied by lena; this call stays denied until 2026-10-07T21:09:14Z
```

## Read the audit log


A ticket writes a request phase, a resolution phase and, once cashed, a consumed phase that names the consuming session. The decider's words ride the resolution. A decision made in the console is recorded under the channel `console`.

{{< console >}}
{{< clicks "Audit" "Kind of record" "Approvals" >}}
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --limit 40
```
{{< /command >}}

```text
#24 [dana] {"data":{"approvalId":"01a1130c-7854-7176-a31c-5b737b0361fa","channel":"console","decidedReason":"Change window CR-2041 is open until 18:00","lane":"hook","phase":"resolution","rule":"ticket-terraform-apply","set":"deploy-ticket","state":"approved"},"type":"straza.audit.approval"}
#25 [dana] {"data":{"approvalId":"01a1130c-7854-7176-a31c-5b737b0361fa","consumedAt":"2026-10-06T21:09:14Z","consumedBy":"01a1130c-9566-7901-a0de-cdc54e2aa5a7","phase":"consumed","rule":"ticket-terraform-apply","set":"deploy-ticket","state":"approved"},"type":"straza.audit.approval"}
#29 [dana] {"data":{"approvalId":"01a1130c-95b0-7716-8150-a521bffdfa95","channel":"console","decidedReason":"No second apply in this window","phase":"resolution","rule":"ticket-terraform-apply","set":"deploy-ticket","state":"denied"},"type":"straza.audit.approval"}
```

The listing is trimmed to these three records and to the fields that matter here.
{{< /cli >}}

## Undo {.nostep}


Turn the set off under Policies with **More** and **Turn off**, or with `strazactl policy deactivate deploy-ticket`. Open tickets keep their state: a pending one still expires on its own clock, and an approved grant that nobody consumes lapses at the end of its grant window.
