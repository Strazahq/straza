---
title: Simulate a call
description: You have asked the live policy about one call, tested a change before it is live, replayed a recorded call, and read which policies govern each role.
summary: >-
  A simulation asks the live policy what one call would do for one subject, with no client, and
  writes nothing. It can lay an unpublished change over the live policies or replay a call from
  the audit log. The console's By role view counts, for each application role, the live rules
  that deny, need approval and allow.
pagetype: how-to
weight: 60
draft: false
tested:
  version: v1.1.0
  platform: Linux, against the enterprise demo stack under the enterprise profile, with strazactl logged in as an administrator. The By role view was read in the console in a headless browser
  date: 2026-09-28
applies_to: both
keywords: simulate coverage dry run
who: Admin
where: Console or strazactl
steps: true
modes: [console, cli]
mode_default: console
---


A simulation asks the live engine what one call would do for one subject, without any client. It writes nothing and records nothing. It runs against the policies active right now, and you can lay a change over them to see what publishing it would do, or replay an event the audit log already holds. The console's By role view looks the other way: instead of one call, it counts for every application role how many live rules deny, how many need approval and how many allow, and marks the roles no policy names yet.

## Before you start {.nostep}


- An administrator's console sign-in, or an admin API token for `strazactl` in `STRAZA_API_TOKEN` minted in the console as [Mint an admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) shows. The token needs `policy:write`, and `audit:read` for the step that replays a recorded call. With `config:read` the output also marks the live snapshot. A simulation changes nothing, but it is a POST to the policy area, which `policy:read` alone does not open.
- At least one live policy set for a role, such as the ones from [Your first deny]({{< relref "guides/write-policy/first-deny.md" >}}) and [Hold a call for a person]({{< relref "guides/write-policy/hold-for-a-human.md" >}}).

## Simulate one call


{{< console >}}
{{< clicks "Policies" "Test a call" >}}

Under Who, pick `dana`. Under What, pick **Shell command**, type `rm -rf /home/dana/work/build` under The command line, and press **Test**. The answer names the outcome, the policy rule and the policy that decided, and the roles dana holds.

{{< shot name="test-answer" caption="The same sheet on a standalone server, asking about alice: the starter policy's rule `block-recursive-delete` denies the call." >}}
{{< /console >}}


{{< cli >}}
Name a real user, whose roles the server resolves, or a set of roles nobody needs to hold. Describe the event with `--tool` and `--command`, or with `--path`, `--app` and `--tool-name` for files and MCP calls. The answer names the rule and the set that decided, and a footer says that the verdict reaches a client only once the snapshot does.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy simulate --user dana --tool shell.exec --command "rm -rf /home/dana/work/build"
```
{{< /command >}}

```text
This call would be denied.
Decided by rule no-rm-rf in policy local-tools-guardrails: Straza: recursive force-delete is denied for this role. Delete the files one by one, or ask an admin to change the local-tools-guardrails policy.
Simulated against the policies live right now, your file included if you passed one. This is today's answer, not a replay of any past decision.

subject   dana · roles local-tools · attestation none
snapshot  30ebb90e7a8eb4fbb7e6c4b3567590fc40d565f47e82468ff291ab9515e8d041 (live)
wire      effect=deny · ruleId=no-rm-rf · setName=local-tools-guardrails · snapshot=30ebb90e
note      this verdict applies once this snapshot reaches the client;
          straza doctor proves a client is governed
```


A call that a rule holds says so in a gate line before the decided-by sentence, in plain words with the deciders named. `--roles` asks for roles instead of a person, which the Policies page cannot do:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl policy simulate --roles local-tools --tool shell.exec --command "kubectl apply -f deploy/app.yaml"
```
{{< /command >}}

```text
This call would be allowed.
gate      needs approval: 5-minute approval hold, deciders
          release-approvers
Decided by rule hold-kubectl-apply in policy kubectl-apply-hold: Straza: kubectl apply needs approval before it runs.
```

The output is trimmed to the verdict lines. The subject, snapshot and wire lines follow as above.
{{< /cli >}}


![Replay: strazactl policy simulate answers for one call with the outcome, the deciding rule and its reason, and the snapshot the verdict came from](../../../static/replays/policy-simulate.png)

### When the call names an object {#object .nostep}


Some servers pin an object type in their manifest, such as ghapp with its repos, and each role on them covers every repo or a named list. A simulation of a call to such a server runs the gateway's object check first. When the check refuses the call, its sentence is the answer and no policy runs.

{{< console >}}
Under What, pick **MCP tool**, then the server and a tool whose calls name a repo, such as `pr_create` on ghapp. A picker for the repo appears, with `Search repos by name` and the line `Pick the repo the call works on.` Pick a repo from ghapp's list, and the preview under it shows the arguments the test sends, such as `args {"repo":"Strazahq/pay-api"}`. Pressing **Test** with no repo picked answers `Pick the repo this call works on.` A server's own Test a call asks the same way.

A covered call names the first role by name that covers it, such as `ghapp-write-payments covers Strazahq/pay-api, id 101.` with the repo's own id. For a repo the list does not hold yet, only a role on every repo covers the call, and the line reads like `ghapp-write covers every repo, Strazahq/pay-new included.` When the check refuses the call, the answer reads `The repo check refused this call before any policy ran.`, then the sentence the agent would read. **Test this call** on an audit record fills in the repo the call named and answers at once. A record that cut a long value fills in no repo, so pick one and press **Test** again.
{{< /console >}}

{{< cli >}}
`strazactl policy simulate` has no flag for the object, so the arguments go in the file that `--event-json` reads, under `args`, such as `{"kind":"tool.pre","tool":"mcp.call","app":"ghapp","toolName":"pr_create","args":{"repo":"Strazahq/pay-api"}}`. The answer then carries a line keyed `repo` that names the covering role in the console's words. For a refused call, the decided-by line reads `The repo check refused this call before any policy ran.` and then the sentence the agent would read, without its `Straza:` prefix.
{{< /cli >}}

## Test a change before it is live


{{< console >}}
Edit a policy on its page and leave the change unpublished. **Test a call** on that page then answers twice, under `Live now` and under `With your unpublished changes`.

{{< shot name="test-unpublished" caption="Two answers for dana's `git status`, under **Live now** and under **With your unpublished changes**." >}}
{{< /console >}}

{{< cli >}}
Pass a file with `-f` and the server evaluates twice: once against the live policies and once with the file standing in for its same-named stored set. Here the file is the document from Your first deny with `git push --force*` added to the deny patterns of its `no-rm-rf` rule:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
cat > local-tools-guardrails-draft.yaml <<'EOF'
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: local-tools-guardrails
  description: Open the local tools for the local-tools role and deny recursive force-deletes with a reason
spec:
  match:
    roles: [local-tools]
  rules:
    - id: local-tools
      events: [tool.pre]
      tools: [shell.exec, file.read, file.write, file.edit]
      effect: allow
    - id: no-rm-rf
      events: [tool.pre]
      tools: [shell.exec]
      command:
        denyPatterns: ["rm -rf *", "git push --force*"]
      effect: deny
      reason: "Straza: recursive force-delete is denied for this role. Delete the files one by one, or ask an admin to change the local-tools-guardrails policy"
EOF
strazactl policy simulate --user dana --tool shell.exec --command "git push --force origin main" -f local-tools-guardrails-draft.yaml
```
{{< /command >}}

```text
live    ALLOW  Decided by rule local-tools in policy local-tools-guardrails.
file    DENY   Decided by rule no-rm-rf in policy local-tools-guardrails: Straza: recursive force-delete is denied for this role. Delete the files one by one, or ask an admin to change the local-tools-guardrails policy.

the live policy says ALLOW; this file says DENY
Simulated against the policies live right now, your file included if you passed one. This is today's answer, not a replay of any past decision.

subject   dana · roles local-tools · attestation none
snapshot  30ebb90e7a8eb4fbb7e6c4b3567590fc40d565f47e82468ff291ab9515e8d041 (live)
```


The file row also shows why one reason per rule can mislead: the new pattern sits in the `no-rm-rf` rule, so a force-push is denied with the force-delete reason. Give each pattern family its own rule and reason before activating.
{{< /cli >}}

## Replay a recorded call


Every audit record of a tool decision carries the event that was judged.

{{< console >}}
{{< clicks "Audit" "rm -rf /home/dana/work/build" "Test this call" >}}

The record's **Test this call** opens the Test a call sheet with that record's call already filled in, and it answers at once.

{{< shot name="audit-test-sheet" caption="The sheet opened from a record, here alice's `rm -rf /tmp/x` on a standalone server, with its answer." >}}
{{< /console >}}

{{< cli >}}
With `jq` installed, save the event fields as a JSON file and hand it to `--event-json`, which replaces the per-field flags.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --user dana --limit 400 | grep '"command":"rm -rf' | head -1 | sed 's/^#[0-9]* \[[^]]*\] //' | jq -c '{kind: .data.event, tool: .data.tool, command: .data.command}' > recorded-event.json
strazactl policy simulate --user dana --event-json recorded-event.json
```
{{< /command >}}

`recorded-event.json` then holds one line with `kind`, `tool` and `command`, and the simulation answers, trimmed to the verdict lines:

```text
This call would be denied.
Decided by rule no-rm-rf in policy local-tools-guardrails: Straza: recursive force-delete is denied for this role. Delete the files one by one, or ask an admin to change the local-tools-guardrails policy.
```
{{< /cli >}}

What comes back is today's answer, against the current snapshot, and not a replay of the decision the record holds.

## Read what governs each role


{{< only form="console" >}}The By role view exists in the console only.{{< /only >}}

{{< clicks "Policies" "By role" >}}

{{< shot name="policies-by-role" caption="The **By role** view, with `Everyone` first and a link in place of each empty `Denied` or `Needs approval` count." >}}

Open the **By role** tab under the page's header. The table has one row per application role, `Everyone` above them, which applies under every role, and an `Outside roles` row below when a policy is scoped by user or identity instead. Its six columns are `Role`, `Policies`, `Denied`, `Needs approval`, `Allowed` and `Recording`. The Policies cell lists the policies that name the row as one chip each, and a chip's hover says whether it is live, live with a saved edit that waits as a draft, or off and deciding nothing.

Each of the three counts sums the row's own live policies, because a policy that is off governs nothing. The `Everyone` floor is not added to a role's number. It is named in the hover of that role's `Denied` count instead. An empty `Allowed` cell is normal under the enterprise profile, because a local tool that nothing allows is denied there anyway.

Hover a count for the split behind the word. A `Needs approval` hover gives one line per policy, each naming the policy and then its split, such as `4 holds · 1 ticket · 2 checked before it runs`, so an automated check reads apart from a call a person decides. An empty `Denied` or `Needs approval` cell shows a link instead of a zero. It reads `Denied…` or `Needs approval…` and opens the New policy wizard with that role already picked, and with the call type too when the Call type filter names one.

## Limits {.nostep}


A simulation proves the decision, never that a machine is governed. `straza doctor` on the machine proves that. Simulating a user who does not exist fails with a request to pass roles explicitly. The subject's attestation defaults to `none`, so a rule that requires `managed` denies in a simulation unless you pass `--attestation managed`.
