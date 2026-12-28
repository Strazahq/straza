---
title: PolicySet grammar
description: Every key of a PolicySet document, with its type, its default and a one-line example.
pagetype: reference
weight: 7
draft: false
keywords: policyset policy grammar yaml keys match rules approve confirm serverCheck classify require harness deviceCert identity users events escape rego capture
---


A PolicySet is one YAML document that selects sessions and holds the rules for their tool calls. The grammar is version `straza.dev/v1beta1`, and the parser refuses a key it does not know, so a typo fails at once instead of matching nothing. `strazactl policy validate -f` checks a file on your machine with no server, and `strazactl drafts check -f` adds the server's checks of the roles the set names. [Policies]({{< relref "concepts/policy-model.md" >}}) explains how rules combine.


```yaml
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: dev-rules
  description: Rules for sessions that hold the dev role
spec:
  priority: 10
  match:
    roles: [dev]
  rules:
    - id: no-force-push
      tools: [shell.exec]
      command:
        denyPatterns: ["git push --force*"]
      reason: "Straza: force-push is denied for dev"
    - id: hold-deploy
      tools: [mcp.call]
      apps: [deploy-tools]
      toolNames:
        allow: ["deploy_*"]
      mode: approve
      approve:
        roles: [release-approvers]
      reason: "Straza: a deploy needs a release approver"
```

## Document


| Key | What it takes | Example |
|---|---|---|
| `apiVersion` | Exactly `straza.dev/v1beta1`. Required. | `apiVersion: straza.dev/v1beta1` |
| `kind` | Exactly `PolicySet`. Required. | `kind: PolicySet` |
| `metadata.name` | Lowercase letters, digits and hyphens, 1 to 64 characters, starting and ending with a letter or a digit. Required. | `name: dev-rules` |
| `metadata.description` | Text. Empty by default. | `description: Rules for dev` |
| `spec.priority` | An integer from 0 to 1000000. The default is 0. | `priority: 10` |
| `spec.match` | The [selectors](#match). Empty by default, which selects every session. | `match: {roles: [dev]}` |
| `spec.rules` | A list of at least one [rule](#rule). Required. | The example above |
| `spec.capture` | The [recording](#capture) of conversations. Absent by default, so this set records nothing. | `capture: {conversations: true}` |
| `spec.escape` | A [Rego module](#escape). Absent by default. | The example under Escape |

Priority never turns a deny into an allow. When several rules fire, it picks the one a decision reports. Among approve and confirm rules, it picks the one that sets who decides and how. The decision reports that rule even over a plain allow of a higher priority.

## Match


| Key | What it takes | Example |
|---|---|---|
| `match.roles` | A list of application role names. Empty by default. | `roles: [dev]` |
| `match.users` | A list of usernames. Empty by default. | `users: [alice]` |
| `match.identity.userType` | A list of `human`, `agent` and `service`. Absent by default. | `userType: [agent]` |
| `match.identity.agencyMode` | A list of `interactive`, `supervised` and `autonomous`. Absent by default. | `agencyMode: [autonomous]` |
| `match.identity.swarmId` | A list of the fleet names your IGA sets. Absent by default. | `swarmId: [scan-fleet-1]` |

Values inside one list combine with OR, and the lists combine with AND.

`match.roles` takes application roles, the roles that carry tool access. A session holds every role its roles compose, so naming the application role covers every way a person holds it. The server's check refuses a business role, an approver role and a Straza role here, and says why. For a business role it names the fix, "Name the application roles it composes instead". A name that is no role yet is allowed and matches nobody until the role exists.

`match.identity` needs at least one of its three lists. Your IGA sets the user type, agency mode and swarm ID of each identity, as [AI agents as identities]({{< relref "guides/connect-identity/nhi-provisioning.md" >}}) shows. An identity that carries none of them matches no identity selector, so a set scoped to `userType: [agent]` does not reach it. To deny such identities too, put the deny in a set with no identity selector. It then applies to people as well, because a deny overrides every allow.

`match.groups` was retired, and the parser refuses it with a sentence that tells you to select on roles instead.

## Rule


| Key | What it takes | Example |
|---|---|---|
| `id` | The same form as a set name, unique in the set. Required. | `id: no-force-push` |
| `events` | A list of [event kinds](#events). The default is `[tool.pre]`. | `events: [permission.request]` |
| `tools` | A list of [tools](#tools). Absent by default, so the rule covers every tool. | `tools: [shell.exec]` |
| `apps` | A list of MCP server names. Absent by default, so the rule covers every server and every local tool. | `apps: [demo-tools]` |
| `toolNames.allow` | A list of [patterns](#patterns) over the MCP tool name. With `tools: [other]`, exact harness tool names, as [Harness tools by name](#harness-tools-by-name) describes. | `allow: ["read_*"]` |
| `toolNames.deny` | A list of patterns over the MCP tool name. With `tools: [other]`, exact harness tool names. | `deny: ["delete_*"]` |
| `command.allowPatterns` | A list of patterns over a shell command. | `allowPatterns: ["git *"]` |
| `command.denyPatterns` | A list of patterns over a shell command. | `denyPatterns: ["rm -rf *"]` |
| `paths.allow` | A list of patterns over the paths a file call touches. | `allow: ["${workspace}/**"]` |
| `paths.deny` | A list of patterns over the paths a file call touches. | `deny: ["**/.env*"]` |
| `interpreters.allow` | A list of patterns over the interpreter a shell command runs. | `allow: ["node"]` |
| `interpreters.deny` | A list of patterns over the interpreter a shell command runs. | `deny: ["python*"]` |
| `require.attestation` | `none`, `advisory` or `managed`. Absent by default. | `attestation: managed` |
| `require.harness` | A list of harness names, each with an optional lowest version after `>=`. Absent by default. | `harness: ["claude-code>=2.1"]` |
| `require.deviceCert` | A boolean. The default is false. | `deviceCert: true` |
| `mode` | `serverCheck`, `classify`, `approve` or `confirm`, as [Modes](#modes) describes. Absent by default. | `mode: approve` |
| `approve` | The [approve block](#approve). Absent by default. | `approve: {class: ticket}` |
| `effect` | `allow` or `deny`. Absent by default, so the side of the pattern that matched decides. | `effect: deny` |
| `reason` | Text the agent and the person deciding read. A deny without one reads "Straza: blocked by policy rule" followed by the set and the rule. | `reason: "Straza: no curl"` |

A rule applies to a call when all of these are true:

- The call's event kind is in `events`.
- Its tool is in `tools`, or the rule has no `tools`.
- It calls an MCP server in `apps`, or the rule has no `apps`. A rule with `apps` never applies to a local tool.

When a rule applies, its `require` is checked first. A session below the required attestation, or on a harness the list does not name, gets a deny from this rule with its reason. Harness names include `claude-code`, `codex` and `gemini`.

No session can meet `require.deviceCert`, because Straza issues no device certificates yet. A rule that sets it denies every call it applies to, and the server's check warns that "require.deviceCert is not implemented yet".

The pattern lists come next, the deny lists first. A match in a deny list is a deny, a match in an allow list is an allow, and without a match the rule does not fire. A rule with no lists uses its `effect`. An interpreter list counts only when the shell command runs a known interpreter, such as `bash`, `python3` or `node`.

The parser refuses a rule that can never fire with "rule needs an effect, a matcher block, or require (it can never fire)". It also refuses `effect: allow` in a rule that has only deny lists, and `effect: deny` in a rule that has only allow lists.

`obligations` was retired. Straza refuses a set that carries it and names the two replacements, `capture.mode: redact` on the set and `approve.notify` on the rule.

## Modes


A mode acts only when the rule's allow wins, because a deny is final. Every mode fails closed.

| Mode | What happens before the call runs | When it fails |
|---|---|---|
| `serverCheck` | The client on the machine asks strazad to decide the call again. | If the client cannot reach strazad, the call is denied even within the offline grace, with "Straza: security layer unreachable for a server-checked action". |
| `classify` | The built-in classifier inspects a shell command, with no model and no settings. Any other call passes. | An error or a missed deadline is a deny. |
| `approve` | A person decides, on a hold or on a ticket, as the [approve block](#approve) sets. | A timeout, a refusal or an unreachable approval service is a deny. |
| `confirm` | The requester alone confirms the call. This guards against an agent's mistake or a prompt injection, and not against the requester. | A timeout or a refusal is a deny. An autonomous session gets a deny at once, because no person stands behind it to confirm. |

A confirm rule takes the same [approve block](#approve), but the requester is the only one who decides. The parser therefore refuses `roles`, `deciders` and `selfApproval` under it, with "mode confirm may not set approve.roles (the requester is the decider)" and a similar sentence for the other two keys. When a confirm rule holds a local tool call, the call is denied. The reason starts "Straza: this call needs the requester's confirmation, on", names where the requester confirms and gives the request's reference.

## Approve


| Key | What it takes | Example |
|---|---|---|
| `roles` | A list of approver roles, or `straza-admin`. Empty by default. | `roles: [release-approvers]` |
| `deciders` | A list with the one value `sponsor`. Empty by default. | `deciders: [sponsor]` |
| `selfApproval` | A boolean. The default is false. | `selfApproval: true` |
| `class` | `hold` or `ticket`. The default is `hold`. | `class: ticket` |
| `timeoutSeconds` | An integer from 1 to 3600, for a hold only. The default is 90. | `timeoutSeconds: 300` |
| `retryTTLSeconds` | An integer from 1 to 600, for a hold only. The default is 60. | `retryTTLSeconds: 120` |
| `ticketTTLSeconds` | An integer from 1 to 2592000, for a ticket only. The default is 86400, one day. | `ticketTTLSeconds: 259200` |
| `grantTTLSeconds` | An integer from 1 to 86400, for a ticket only. The default is 3600, one hour. | `grantTTLSeconds: 7200` |
| `binding` | `call` or `tool`. The default is `call`. | `binding: tool` |
| `bind` | `fingerprint` or `predicate`, for a ticket only. The default is `fingerprint`. | `bind: fingerprint` |
| `notify` | A list of `console`, `slack` and `push`. Empty by default, so every configured channel announces. | `notify: [console, push]` |

The parser refuses the block in a rule with another mode or none, with "approve block requires mode: approve or mode: confirm". It also refuses `timeoutSeconds` and `retryTTLSeconds` on a ticket.

An approve rule with no `roles`, no `deciders` and no `selfApproval` sends each request to the person behind the agent. That is the agent's sponsor, or the person themself when they run their own agent. An agent with no usable sponsor is denied at once, and the server's check warns about such a rule with "no approver named".

In `approve.roles`, the server's check refuses an application, business or Straza role with "only approver roles or straza-admin may decide", and an unknown name with "create it first". For an autonomous session `selfApproval` is always off, whatever the rule says.

A hold waits for the decision. The held MCP call keeps its connection open until someone decides or `timeoutSeconds` runs out. If `approval.gatewayHoldSeconds`, 120 by default, runs out first, the call answers that the approval is pending. A local tool call is denied at once with the request's reference. After either answer, the agent sends it again once approved. One approval runs one call, the held call or one identical retry by the same person in the same session within `retryTTLSeconds` of the decision.

A ticket never waits. `ticketTTLSeconds` is the window in which a person decides. `grantTTLSeconds` is the time after the approval in which one later call may run. That call must match the approved one under the same rule of the same set, and it may come from any session of the requester.

The call decides what an approval covers, and `binding` matters only for MCP calls.

| Call | What the approval covers |
|---|---|
| An MCP call, `binding: call` | The tool and its exact arguments |
| An MCP call, `binding: tool` | The tool with any arguments, for a tool whose arguments change on every call |
| A shell command | The command |
| Text that Codex types into a running shell | The whole input, which names the shell |
| A file, web fetch or subagent call | The harness tool, its paths or web address, and its whole input, such as the content or the prompt |
| Such a call from the Python kit, or from a harness that sent no input | Only the tool and its paths or address |
| A tool sent as `other` | Its name and the arguments sent |

`bind: predicate` is reserved and works exactly like `fingerprint`, and the server's check says so.

`notify` limits which channels announce a request. A person can still decide on every surface. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#approvals" >}}) says what happens when each window runs out.

## Patterns


- A pattern is a glob, or a Go regular expression when it starts with `re:`. Either one must match the whole value.
- In a glob, `?` matches one character. In a command or a tool name, `*` matches any run of characters, spaces included.
- In a path, `*` stops at `/` and `**` crosses it.
- `/etc/**` covers everything in the folder and not the folder itself, so add `/etc` when a search of the whole folder must match too. A search names the folder it starts in, so a deny on `/home/joe/secrets/**` does not stop a search of `/home/joe`.
- `${workspace}` stands for the session's workspace, and a relative path in a call is read against it. A path inside the workspace also matches by its full name, so a deny on `/etc/**` holds for an agent that was started in `/etc`.
- A command pattern runs against the command as written, against its words joined with single spaces, and against each word alone, so quoting and extra spaces do not slip past a deny.
- A call that touches several paths is denied when any path matches a deny, and allowed only when every path matches an allow.
- Matching is case-sensitive, except the drive letter of a Windows path.
- Write a Windows path with `/` or with a backslash, so `C:/Users/**` and `C:\Users\**` mean the same. A pattern that starts with `re:` is used as you wrote it, so use `/` and a lowercase drive letter.

## Events


| Kind | When it fires | Can it stop a call | Harnesses that send it |
|---|---|---|---|
| `session.start` | A session starts | No | claude-code, codex, gemini, python-sdk |
| `prompt.submit` | A person sends a prompt | No | claude-code, codex, gemini, python-sdk |
| `tool.pre` | Before a tool runs | Yes | claude-code, codex, gemini, python-sdk, and the MCP gateway |
| `tool.post` | After a tool ran | No | claude-code, codex, gemini, python-sdk |
| `permission.request` | The harness asks permission for a tool | Yes | claude-code, codex |
| `subagent.start` | A subagent starts | No | claude-code, codex |
| `subagent.stop` | A subagent stops | No | claude-code, codex |
| `session.end` | A session or a turn ends | No | claude-code, codex, gemini, python-sdk |
| `compact.pre` | Before the harness compacts its context | No | claude-code |

The MCP gateway checks a call once, as `tool.pre`, so a rule for MCP calls whose events leave out `tool.pre` never fires there. When none of the kinds you pick fires on a harness, the console's rule editor and the server's check both warn, and name the harnesses whose sessions the rule does not cover. `GET /v1/admin/policies/event-support` returns the same table. An event kind Straza does not know is denied before any rule is read.

## Tools


| Tool | What it covers |
|---|---|
| `shell.exec` | A shell command |
| `file.read` | Reading a file |
| `file.write` | Writing a file |
| `file.edit` | Editing a file |
| `net.fetch` | Fetching a URL |
| `mcp.call` | A call to a tool of an MCP server |
| `task.spawn` | Starting a subagent or a task |
| `other` | A harness tool Straza cannot classify. The call carries the tool's own name. |

An MCP call that no rule matches runs when one of the caller's roles has access to the tool, and is denied when none has. Every other tool that no rule matches takes the profile default, as [Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md#no-rule" >}}) shows.

## Harness tools by name


A harness can have tools Straza does not classify, such as a tool Claude Code added after your Straza release, or a business tool of your own LangChain agent. Such a tool reaches policy as `other` with its own name. The enterprise profile denies it, and the reason names the tool and the rule that would allow it. A rule that lists `other` in `tools` and names the tool in `toolNames` allows, holds or denies exactly that tool:

```yaml
- id: allow-subagent-handback
  tools: [other]
  toolNames: { allow: [SubagentHandback] }
- id: hold-refunds
  tools: [other]
  toolNames: { allow: [refund_order] }
  mode: approve
  approve: { deciders: [sponsor] }
```

- Names are exact and case-sensitive. The server refuses a pattern such as `Sub*`, because a pattern matches no tool here.
- The rule governs only the tools it names, so its `require` never affects another tool.
- When a later Straza release classifies a tool you named, for example as `task.spawn`, your rule still governs it beside the `task.spawn` rules. A deny from either wins.
- You cannot newly allow a tool by name when Straza already classifies it, such as `Bash`, because the rules for its kind would then no longer narrow it. Allow it with a rule for its kind. Denying it by name works.
- The rule lists only `other` in `tools` and carries no `apps`, `command`, `paths` or `interpreters` block.
- A client older than this feature sends no name, so its unknown tools stay denied, with a reason that says to update the client.

strazad sends its table of harness tool names to every machine with the policy, so for a new harness tool you upgrade strazad and no client. A client of release 2.5 or older ignores the table.

When strazad knows a tool and the client on a machine does not, the machine checks the call against the rules for `other` and for the tool's kind. A deny from either set of rules denies the call. Otherwise an approval or a confirmation from either holds it, and then an allow from either lets it run.

To find the tools a harness added, list the tool records whose `tool` is `other`. Their `toolName` names the tool, and `arguments` shows what it was asked:

```sh
strazactl audit tail --type straza.audit.tool --limit 500 | grep '"tool":"other"'
```

## Capture


| Key | What it takes | Example |
|---|---|---|
| `capture.conversations` | A boolean. Required in the block. | `conversations: true` |
| `capture.mode` | `verbatim` or `redact`. The default is `verbatim`. | `mode: redact` |

Recording is off unless a set that matches the session turns it on. When matched sets disagree on the mode, `redact` wins. The parser refuses `mode` without `conversations: true`, and the server's check warns about a verbatim set with an empty `match`, because it records every session in full. [Record a conversation]({{< relref "guides/write-policy/capture.md" >}}) shows a recording set.

## Escape


| Key | What it takes | Example |
|---|---|---|
| `escape.rego` | A Rego module in `package straza.ext`. Absent by default. | The block below |

The module runs after the rules and can only add denies. Straza reads its `deny` rules and nothing else, and refuses a module that declares an `allow` rule. The input is the call as `input.event`, the identity behind the session as `input.subject` and the rules' decision as `input.decision`. A deny message reaches the agent with `Straza: ` in front of it.

A client that knows a tool only from [strazad's table](#harness-tools-by-name) asks the module twice, about the call as `other` and as the tool's kind. If a rule allows only one of the two, `input.decision` is that rule's decision both times.

```yaml
escape:
  rego: |
    package straza.ext

    deny contains msg if {
      input.event.tool == "shell.exec"
      contains(input.event.command, "sudo")
      msg := "sudo is not allowed"
    }
```

The modules that apply to one decision share a deadline of 100 ms. When they run past it, the decision is a deny. A module may not reach the network, the file system or the process environment, or call a built-in that can run far past the deadline in a single call. The refused built-ins are `http.send`, `net.lookup_ip_addr`, `json.match_schema`, `json.verify_schema`, `opa.runtime`, `strings.render_template`, `rego.parse_module`, `graph.reachable_paths`, `bits.lsh`, `net.cidr_contains_matches`, `glob.match` and the six `graphql` built-ins. The refusal names the policy set, the built-in, its line and the reason:

```text
policy: set rego-glob: its Rego module calls glob.match on line 4, and Straza refuses that built-in because a single call of it can run far past the 100 ms decision deadline or crash the process, and Straza checks that deadline only between calls. Remove the call from the module
```
