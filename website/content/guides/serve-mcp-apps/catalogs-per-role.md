---
title: Access per role
description: One application role reaches chosen tools of one MCP server, and you have read what its sessions see and why.
summary: >-
  A session's tools are an intersection: what the server lists, capped by its manifest and
  narrowed to what the session's roles have access to. An application role's access row opens a
  tool, and policy then gates it with a deny, an approval or a record. A server that no role of
  the session reaches does not exist for it.
pagetype: how-to
weight: 30
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server in an Alpine container on Linux, with the demo stack's MCP reference server installed as demo-tools and as scout-tools, strazactl on an admin API token minted in the console, and the live session made through straza mcp from the enrolled machine of alice, who holds scout-tools-readers alone. Every CLI step ran, apps bind included. The console steps were read from the console's source and not clicked
  except: the console steps, read from the console's source
  date: 2026-10-06
applies_to: both
keywords: catalog role access binding visibility
who: Admin
where: Console or strazactl, and the agent's machine
steps: true
modes: [console, cli]
mode_default: console
---


A session's tool catalog is an intersection. The server's tools are capped by the manifest's exposure and narrowed to what the session's roles have access to. Straza leaves a tool whose input schema is not an object schema out of the server's tools, as [When the server's tools change]({{< relref "guides/serve-mcp-apps/add-a-server.md#tool-changes" >}}) explains. An access row opens a tool, and policy gates it: a tool a role has access to runs, unless a policy denies the call or holds it for a person. Every listed tool is still decided again on each call.

{{< diagram name="gateway-catalog" caption="A session sees a tool only when the server lists it, the manifest exposes it and a role's access row reaches it, and policy then hides what it denies." >}}


An MCP server that no role of the session has access to does not exist for that session. Calling one of its tools answers `unknown tool`, the same answer a misspelled name gets.

## Before you start {.nostep}


- A login of a Straza administrator.
- An installed MCP server that runs. This page continues with the `scout-tools` server from [Add a server]({{< relref "guides/serve-mcp-apps/add-a-server.md" >}}). If you already made its role `scout-tools-readers` there, skip the first step.

## Create the role with its access


{{< console >}}
{{< clicks "Roles" "New role" "Application role" >}}

{{< shot name="role-new-1" caption="The first step with the server `scout-tools` picked and `readers` typed after its name." >}}

The first step, `Kind, server and name`, picks the server, then the name. The name starts with the server's name and a hyphen, and you type the word after it, here `readers`. Press **Next: Access**. On Access, the question **Which tools** offers three answers:

| Answer | What the access row stores |
|---|---|
| Only the tools you tick | the names you tick, so a tool the server gains later stays out |
| Every tool it has today | every name the server has today, so a tool it gains later stays out |
| Every tool, and tools added later | the glob `*`, so a new tool is reached the day it appears |

Tick `echo` and `get-sum`, leave **On a call** on `Allow every call`, and press **Next: Review**. Review shows what the role reaches and holds the same role as commands in the fold `The same role as strazactl commands`. Press **Save and publish**.

{{< shot name="role-new-3" caption="Review, with the tools the role reaches, what will happen and the fold with the same role as commands." >}}

A server's page offers the same door: open the server, its tab Server roles, and **Add role**.
{{< /console >}}


{{< cli >}}
Create the role on the server in one step, with the tools it reaches by name. Its name is the server's name, a hyphen and a word of your own:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl roles create scout-tools-readers --app scout-tools --tools echo,get-sum --description "Tool access to the scout-tools server"
```
{{< /command >}}

{{< see >}}`created role scout-tools-readers (01a1130c-626e-708c-b1d3-3ff9344e3351) on the server scout-tools`, with an id of your own.{{< /see >}}

`--tools` is required with `--app`, because the command takes no silent default. `--tools '*'` stores the glob, which means every tool, including tools added later.
{{< /cli >}}


Access attaches to roles of the `application` kind. An application role that reaches a server belongs to that server, so the identity manager shows it as that server's role. Only a global admin may give the glob. A server's own admin names the tools one by one. A name that does not begin with the server's name and a hyphen is refused, and so is a kind other than application. People who work with two servers hold a business role that composes one application role per server. An application role made in the CLI without `--app` belongs to no server and is there for policy rules only, so a new access row for it is refused.

## Preview what the role sees


{{< console >}}
{{< clicks "Roles" "scout-tools-readers" "Access" >}}

{{< shot name="role-access" caption="The Access tab of scout-tools-readers, with one row for scout-tools, its tools and `2 allowed` under Policy." >}}

The Access tab has one row per server the role reaches, with the columns Server, Tools and Policy. Its Policy column counts the role's tools by outcome, such as `2 allowed`.
{{< /console >}}


{{< cli >}}
The preview builds the catalog for a hypothetical holder of the role, without a session. One row per tool or server carries a status for scripts and a reason for people:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl catalog preview --role scout-tools-readers
```
{{< /command >}}

```table
subject: roles=scout-tools-readers
SERVER       TOOL     STATUS        REASON
demo-tools            no_binding    no role of this subject has access to this server
scout-tools  echo     visible       has access, no policy gates it
scout-tools  get-env  matcher_miss  not in the role's access row on this server
scout-tools  get-sum  visible       has access, no policy gates it
```

Once the policy set of step 4 exists, `approve_gated` reads "has access; scout-tools-readers-access, rule scout-tools-get-sum-approve, holds it for the person behind the agent up to 90 s". `hidden_policy` shows the reason of the rule that denies the tool, or "Straza: blocked by policy rule scout-tools-readers-access/block-get-env" when the rule gives none. A server the role reaches with no tool list yet yields one server-level `not_running` row, such as "has access, but the server is degraded: requires a credential and none is stored".

Misspell the role and the preview says so above the table: "no role named scout-tools-reader exists; this preview is for a hypothetical subject." `--role` follows the roles that role composes, so asking for a business role shows what the application roles it composes reach. `--app` filters to one server.
{{< /cli >}}

## Assign the role


The access row is only the server side of the setup. A real session sees the tools once its person or agent holds the role. In a deployment fed by your identity manager, the assignment comes over SCIM instead.

{{< console >}}
{{< clicks "Users" "alice" "Assign a role" "scout-tools-readers" "Assign scout-tools-readers" >}}

{{< shot name="user-assign-confirm" caption="The Assign a role dialog for dana, with scout-tools-readers picked and what she gets." >}}

**Assign a role** sits beside **Roles** on the **Access** tab of the user's page. Put the holder's name in place of `alice`.
{{< /console >}}

{{< cli >}}
Put the holder's username in place of `<username>`. The second command resolves that holder's actual roles:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl assign scout-tools-readers --user <username>
strazactl catalog preview --user <username> --app scout-tools
```
{{< /command >}}
{{< /cli >}}

## Gate a tool in policy


No allow rule is needed for a tool a role has access to. A rule is written when a tool needs approval, a deny or a record. A call that needs approval is a hold or a ticket, and the person behind the agent or an approver role decides it.

{{< console >}}
{{< clicks "Roles" "scout-tools-readers" "Edit access" "Choose per tool" "Needs approval" "Save and publish" >}}

{{< shot name="role-edit-access" caption="The row of `get-sum` under **Choose per tool**, set to **Needs approval** with a hold of up to 2 minutes." >}}

**On a call** offers `Allow every call`, `Require approval for every call` and `Choose per tool`. Under Choose per tool, pick **Needs approval** on the row of `get-sum`. The console writes the policy rule into the role's own policy, `scout-tools-readers-access`, in the same draft as the access row. When the check has a warning, such as no push lane or Slack, a dialog opens. Read it and press **Publish**. Opening the editor again reads those rules back, so a choice is changed where it was made.
{{< /console >}}

{{< cli >}}
A policy set written by hand holds `get-sum` for the person behind the agent the same way:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
cat > scout-tools-readers-access.yaml <<'EOF'
apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: scout-tools-readers-access
  description: The policy set of scout-tools-readers. Gates for the tools it has access to.
spec:
  priority: 50
  match:
    roles: [scout-tools-readers]
  rules:
    - id: scout-tools-get-sum-approve
      events: [tool.pre]
      tools: [mcp.call]
      apps: [scout-tools]
      toolNames:
        allow: ["get-sum"]
      effect: allow
      mode: approve
      approve:
        timeoutSeconds: 90
      reason: "Straza: get-sum needs approval"
EOF
strazactl policy apply -f scout-tools-readers-access.yaml
strazactl policy activate scout-tools-readers-access
```
{{< /command >}}

```text
applied scout-tools-readers-access (Off, 01a11310-297d-7497-9498-37eae8d8a0a1)
published scout-tools-readers-access, it is live now; new snapshot 2fdd5bd3fa40c80a473c78baad285eddb87e7e47e8905643b9ddc5c88a93ed35
```
{{< /cli >}}


An `approve` block with no `roles` routes the request to the person behind the agent: an agent's sponsor, or the person who runs their own agent. To deny a tool instead, write `effect: deny` with a reason, and the preview reports it as `hidden_policy` with that reason. [Your first deny]({{< relref "guides/write-policy/first-deny.md#deny-a-tool-of-an-mcp-server" >}}) writes such a rule.

## Read a live session's list


{{< only form="cli" >}}This check runs on the agent's enrolled machine.{{< /only >}}

An enrolled agent holding the role gets the tools it has access to and the built-in `straza__whoami`, each name prefixed with the server:

{{< command terminal="Agent's machine" purpose="client" >}}
```sh
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"docs-example","version":"1"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"demo-tools__echo","arguments":{"message":"not in my catalog"}}}'; sleep 5; } \
  | straza mcp --harness claude-code
```
{{< /command >}}

```text
{"jsonrpc":"2.0","id":2,"result":{"tools":[{"description":"Echoes back the input string","name":"scout-tools__echo", ...},{"description":"Returns the sum of two numbers","name":"scout-tools__get-sum", ...}]}}
{"jsonrpc":"2.0","id":4,"error":{"code":-32602,"message":"unknown tool \"demo-tools__echo\""}}
```

A `sleep` holds the pipe open while the replies come back, because the proxy stops when its input ends. The initialize reply and every field of a tool but its name and description are trimmed from the output. The recording predates `straza__whoami`. On the demo stack `demo-tools` is running, and to this session it does not exist. The cost of hiding it is that a missing access row shows up as a missing tool rather than a deny with a reason. A call to `scout-tools__echo` runs, and its audit record reads effect allow, allowed by the access row of scout-tools-readers, with no rule.

## Verify


The role's SCIM rendering carries the same computed access, so an identity manager certifying the role sees `"tools":["scout-tools:echo","scout-tools:get-sum"]` and `"policies":["scout-tools-readers-access"]` under its extension, beside `"server":"scout-tools"`, the server the role belongs to.

{{< console >}}
{{< clicks "MCP servers" "scout-tools" "Tools" >}}

The Tools tab lists every tool of the server with what it does, the roles that reach it and what policy does to a call.
{{< /console >}}

{{< cli >}}
`strazactl apps show` reads the whole server. Below it is shown after the steps of [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) and of this page:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps show scout-tools
```
{{< /command >}}

```text
scout-tools: running (remote runtime, source api, version 0)
checked:     8s ago, last healthy 8s ago
tools:       3: echo, get-env, get-sum
reached by:  scout-tools-readers
admin role:  mcp-admin-scout-tools (its holders administer this server and no other)

ACCESS
ID                                    ROLE                 TOOLS          HOW THEY RUN
01a1130c-626e-73e7-aafc-008a38fdcf7c  scout-tools-readers  echo, get-sum  echo runs, get-sum needs approval (scout-tools-readers-access)

SECRETS
SCOPE  ROLE                 KIND    FINGERPRINT  SET
app    -                    static  19c6         2026-10-06T21:12:24Z
role   scout-tools-readers  static  f0b5         2026-10-06T21:12:24Z
```

`strazactl bindings list` shows every access row with its id. To keep a role's access in a reviewed file, `strazactl roles export scout-tools-readers` prints the role as a Role document with its access row, and `strazactl drafts create -f scout-tools-readers.yaml` proposes the edited file as a draft, which a person then publishes. In the console, **Export YAML** on the role's page writes the same file.
{{< /cli >}}

## Undo {.nostep}


Remove the access row, and the role's preview falls back to `no_binding` for the server. The removal is an audit record with the actor, the role and the tools.

{{< console >}}
{{< clicks "Roles" "scout-tools-readers" "Access" "Remove access" "Remove access" >}}

The dialog says `scout-tools-readers loses every tool of scout-tools in every live session.` To delete the role itself, press **Delete role** on its page and confirm with **Delete role**.
{{< /console >}}

{{< cli >}}
Remove the access row by its id:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps unbind 01a1130c-626e-73e7-aafc-008a38fdcf7c
strazactl catalog preview --role scout-tools-readers --app scout-tools
```
{{< /command >}}

```table
removed scout-tools-readers's access to scout-tools
subject: roles=scout-tools-readers
SERVER       TOOL  STATUS      REASON
scout-tools        no_binding  no role of this subject has access to this server
```

`strazactl apps bind` gives the role its one access row on the server back. Without `--tools` the row is every tool, including tools added later, which only a global admin may give:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps bind scout-tools --role scout-tools-readers --tools echo,get-sum
```
{{< /command >}}

It answers `gave scout-tools-readers access to scout-tools: echo, get-sum. They run unless a policy gates them. Assign the role on Users or through your identity manager.` To change the tools of a row that exists, edit `spec.bindings` in the output of `strazactl roles export scout-tools-readers` and propose that file with `strazactl drafts create -f`.

`strazactl roles delete scout-tools-readers` asks once, then removes the role. `--yes` skips the question for scripts.
{{< /cli >}}


Deleting the role removes its assignments and access rows. It also turns off every live policy set whose match names only that role, since such a set would match nobody, and names each one in its answer. The delete answers `409` while a live policy set names the role in `approve.roles`, with the set and the fix in the sentence. A product role, one whose name begins with `straza-`, answers `409` as well and is never deleted, so take a holder's access away by removing their assignment.

## Limit a role to some repositories {#covers .nostep}


On a server that pins an object type, as [Add a server]({{< relref "guides/serve-mcp-apps/add-a-server.md#objects" >}}) pins ghapp's repositories, the access row also says which repositories the role covers. It takes one of two forms. `covers: every` covers every repository, the ones the server lists later included. `covers: {objects: [...]}` names the repositories, each as the exact value a tool's `repo` argument carries. This role file gives three write tools on two repositories:

```yaml
apiVersion: straza.dev/v1beta1
kind: Role
metadata:
  name: ghapp-write-payments
spec:
  kind: application
  description: Write tools of ghapp on the payments repos
  server: ghapp
  bindings:
    - app: ghapp
      tools: [issue_create, pr_create, pr_merge]
      covers:
        objects: [Strazahq/pay-api, Strazahq/pay-web]
```

Propose it with `strazactl drafts create -f ghapp-write-payments.yaml`, as any role file. In the console the same choice sits under the tools of the role's **Edit access**, at **On which repos**, with the cards **Every repo** and **These repos**, and these repositories are ticked in the server's list. Straza resolves each named repository to its id in the list it last fetched and stores both, so a rename keeps the role covering it, and a repository deleted and made again under the old name is not covered. `strazactl roles export` writes the repositories under their current names, sorted, and never an id.


{{< fails >}}
`ghapp-write-payments binds tools that work on repos. Say which repos it covers: every repo, or these repos by name.`
: Every row on a pinned server needs a covers line. Add `covers: every` or the repositories by name.

`Strazahq/pay-old is not in ghapp's repo list. Compare the name with ghapp's Repos tab or strazactl apps objects ghapp. If the repo is new, refresh the list with strazactl apps objects refresh ghapp, then try again.`
: Spell the repository as the list holds it, byte for byte. A repository created after the last listing joins after the refresh the sentence names.

`repo_list cannot be in a role on some repos: nothing keeps it to them. Make a role on every repo for it.`
: Take the tool out of this role and put it in a role with `covers: every`.
{{< /fails >}}


Only two kinds of tool fit a role on some repositories: a tool whose calls name the repository, which on ghapp is every tool except `repo_list`, and a tool that touches none. A tool that can reach every repository at once, such as `repo_list`, goes in a role on every repository, and so does a tool the pinned block leaves out. Straza does not check what a role's own login reaches yet, so a tool whose calls name no repository and leave the limit to the credential goes there too for now. The glob `*` takes in such tools and every tool the server adds later, so a role on some repositories names its tools one by one. In the console's editor such a tool cannot be ticked while **These repos** is chosen, and its row carries the same sentence as the check.


The gateway checks every call to such a server against all the roles the caller holds that bind the tool, before any policy runs, so no rule can allow a call it refuses and a refused call spends no approval. A call that names a repository goes through when one of those roles covers it. The first such role by name grants the call, and the audit record and the credential lookup both name that role. A tool that can reach every repository needs a role with `covers: every`. When no role covers the repository, the agent reads `Straza: pr_create on Strazahq/site was refused: none of your roles on ghapp covers that repo. Your roles cover pr_create on Strazahq/pay-api and Strazahq/pay-web. Check the repo's name, or ask an admin for a role that covers it.` A repository the list does not hold gets the same sentence, so a refusal never tells an agent whether a repository its roles do not cover exists, and such a call asks for a listing, at most once a minute per server. A call whose `repo` argument Straza cannot read is refused for every role, a role on every repository included, such as a call that sends `repo` twice, sends it as a number or leaves it out. A role on every repository covers a repository created a minute ago at once.

When a role on some repositories grants a call, the server receives the repository's id in the call's `_meta`, under `ai.straza/object-id`. ghapp then refuses a repository deleted and made again under the same name, and it makes its GitHub token for that one id. An access row on a pinned server with no covers line covers no repository, and neither does one whose line Straza cannot read. The role's **Access** tab says `Say which repos this role covers.` on a row with no line. `admin.serverAdminsCoverEvery`, true by default, lets a server admin write `covers: every` on a role their server owns, as [Delegate one MCP server]({{< relref "guides/operate/delegate-one-server.md#covers" >}}) shows.

## Caveats {.nostep}


The server logs "gateway tool catalog is large. Consider tightening this role's access rows" when a role's catalog passes `apps.catalog.warnSize`, 100 tools by default, and serves the list in pages of `apps.catalog.pageSize`, 200 by default. A role with access to every tool of every server is a sign that the access row, and the role, are too broad.

## Next {.nostep}

[The apps directory]({{< relref "guides/serve-mcp-apps/gitops-apps-directory.md" >}}) keeps server manifests under version control.
