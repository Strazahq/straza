---
title: Overview and Audit
description: You read the deployment's health on Overview, then find any decision on Audit, check it against the hash chain and test the same call again.
summary: >-
  Overview is the first page of the console and lists what needs a person now, such as waiting
  approvals, failed servers or a broken audit chain. Audit is the hash-chained record of every
  decision and change, which your browser re-hashes as it loads. From any decision, Test this
  call asks the policy that is live now again.
pagetype: how-to
weight: 10
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server on Linux, read as the admin in headless Chromium after a person's machine had sent allowed, denied and held calls through the hook, with strazactl audit verify run from a terminal
  date: 2026-10-06
applies_to: both
who: Admin
where: Console
steps: true
keywords: console overview audit chain verified live tail lens search record test this call export verify
---


Overview is the first page the console opens, and it says what needs a person now. Audit is the hash-chained record of every decision and change, read in your browser. Overview opens to a session that holds the `config` area, and Audit to one that holds the `audit` area, so a delegated admin may see one without the other, as [Delegated administration]({{< relref "guides/operate/delegated-admin.md" >}}) explains.

## Before you start {.nostep}

- A console sign-in as an admin, at `/console/` on your server with **Sign in**. [Try it on one laptop]({{< relref "evaluate/try-it-on-one-laptop.md" >}}) shows the sign-in on a standalone server.
- Some decisions on the chain, such as the deny and the allow of the first session.
- For the last step, `strazactl` with your server's URL in `STRAZA_SERVER` and an [admin API token]({{< relref "guides/console/settings.md#mint-an-admin-api-token" >}}) that holds `audit:read` in `STRAZA_API_TOKEN`.


{{< fails >}}
`This sign-in answer was not started in this tab, or it is more than 10 minutes old, so Straza did not use it. Press Sign in to start again.`
: The answer that came back from the sign-in was started in another tab, or more than 10 minutes ago. Press **Sign in** again.
{{< /fails >}}

## Read the summary


{{< clicks "Overview" >}}

The page opens on the **Summary** tab. The strip at the top counts the MCP servers running, the active sessions, the active users and the live policies. Under it, **Tool decisions** charts the calls the gateway and the hooks decided as **Allowed**, **Denied** and **Needs approval**.


Its switch sets the window of the chart and of the three panels under it, and each of the three shows the window as a pill beside its title. **1 hour** charts the calls per minute and refreshes every 5 seconds. **24 hours** and **7 days** chart them per hour. **30 days** charts them per day, and the switch in the page header sets whether a day is a UTC day or a local one. In every window but **1 hour**, a pill under each of **Allowed** and **Denied** gives the count of the period before, such as `172,899 the 7 days before`.


**Custom** opens the fields **First day** and **Last day** for a period of your own. The last day can be today. Straza keeps these counts for 62 days, so the first day can be that far back. For a period of up to 7 days the chart shows hours, and for a longer one days. You see the pill of the period before when that period lies in the 62 days too. The address of the page holds the window you chose, so you can share it as a link.

After the upgrade that adds these counts, and once more after the one that adds the approved calls to the list below, Straza counts the records of the last 62 days in the background. Until that is done, **7 days**, **30 days** and **Custom** show **Counting older records** and a pill such as `counted up to 21 Nov`, and no window shows the pill of the period before. **1 hour** and **24 hours** work in the meantime.


The console adds no users. People and agents arrive over SCIM from your IGA, or an admin creates them with `strazactl`. Where Straza takes people from Microsoft Entra ID, people arrive from the [role groups in Entra]({{< relref "guides/connect-identity/entra-role-groups.md" >}}) instead.


The foot of the menu names the profile and the strazad build, and its tooltip adds the commit and the Go version.

{{< shot name="overview" caption="The **Summary** tab with **Tool decisions** and its window switch." >}}

Beside the chart, **Needs attention** lists only what a person should act on: approvals that wait, drafts that wait for review, MCP servers that failed or degraded, a broken audit chain, live updates that are off, and audit sinks with undelivered events. With role groups in Entra, it also lists a read of Entra that fails and a role whose removals wait for an administrator. For a full administrator it also names a client assertion key whose certificate expires within 30 days or has expired, when a provider uses Entra or role groups in Entra are on, and a key that has been staged for over a day without a promote. A line reads, for example, `1 draft waits for review. Oldest: alice, 16 m ago.`, and opens the area where you act. An audit sink's line has the button **Replay** instead, to press once its target is fixed. Below it, the configuration note counts the settings that loosen the server, and **System details** opens them. A fresh standalone server shows `4 relaxed`, because its defaults suit a first try on one machine.


**Calls denied or sent for approval** lists up to five rows with the most calls that were denied or still wait for approval in the window. A row is a tool and an outcome. Under them are up to five tools with the most approved calls, and the row **other tools** holds the approved calls of the rest. **View reason** in a row shows the newest recorded reason, and in an approved row also who approved the call and when. **Open in Audit** opens the record that carries it. **Approval requests** counts the requests that ended as **Approved**, **Denied** or **Expired**, and its **Approved** is the sum of the approved rows in the list. An expired request got no answer in time. **Calls by server** shows the six rows with the most tool calls. A row is an MCP server, or **Harness tools** for the calls the hooks decided on the agent's own tools. The columns are **Calls**, **Denied** and **Failed**. Failed counts the calls that ran and ended in an error or a timeout. Straza keeps a separate count for about 500 different servers and tools per hour. In an hour with more, the rest still count in the totals but are missing from both lists, and both lists then show `500 names an hour counted`. The foot line, `Newest records verified, up to 25`, is this page's chain check.

{{< see >}}The counts match what you expect of your deployment, and the foot line says `Newest records verified, up to 25`.{{< /see >}}

## Read the activity and the system details


{{< clicks "Overview" "Activity" >}}

**Recent changes** lists the newest control plane changes in words, such as `Published a draft` or `Enrolled an approver phone or browser`, with who made each one. **Recent audit events** shows the newest records. Its **Follow** switch is off by default, and once you turn it on the list refreshes every 30 seconds. This browser remembers your choice.

{{< clicks "Overview" "System details" >}}

{{< shot name="overview-system" caption="**Security configuration** on System details, with each relaxed setting, what it costs and the key that sets it." >}}

The tiles count sessions, users, MCP servers, policies, waiting approvals and the newest record of the audit chain. **Security configuration** names each relaxed setting with what it costs, such as `Local tool default` with `A local tool no policy rule names is allowed.`, and links the row in Settings that says where to set it. **Active sessions** lists up to ten sessions with their harness, the client version and the hook configuration each one reported. A session whose client was built from a different commit than the server reads `differs from Straza` under its version, and its tooltip names the commit the session started on and the server's. The panel's header counts the marked sessions among the governed ones only, such as `1 client build differs from Straza`, so a marked console or strazactl row is left out of it. The check compares commits, not version strings, because a release build and a build from a checkout spell the version differently. A session keeps the build it started on, so after a box upgrades, its open session stays marked until it ends. That is at most `governance.sessionMaxLifetime` after its start, 12 hours by default, and the box's next session shows the new build. Sessions that started before the server recorded commits carry none and are never marked.

## Open the audit chain


{{< clicks "Audit" >}}

Above the table, the status line reads `Chain verified`, with the newest record, such as `Newest record 43`. The Overview card re-hashes the 25 newest records in your browser, and the Audit screen re-hashes every record it has loaded, starting with the newest 200. The table is a live tail that polls every second, and each new record is checked against the one before it.

{{< shot name="audit-list" caption="The newest records on Audit. Each denied `rm -rf` has a red edge and a tinted row." >}}

Each row shows **Seq**, **Time**, **Who**, **Type**, **Outcome**, **Action** and **Reason**. A denied call has a red edge and a tinted row. When a call to an MCP server ended ok, it stays one row, its allowed row, with the time the call took beside the chip, such as `212 ms` or `30.0 s`. A call that did not end ok gets a second row that shows how it ended. Its **Outcome** reads `tool error`, `error`, `timeout` or `unknown`, with the time beside it. For `error` and `unknown`, its **Reason** holds the error class, such as `credential rejected`. The end of a call whose allowed row is not in the table keeps a row of its own, and it can read `ok`. A shell command fits on one line in the **Action** cell: its commands joined by their operators, a here-document as its opener, such as `python - <<'EOF'`, and `+7 lines` beside it when the command has more lines. On a server that pins its objects, the **Action** cell names the object after the tool, as in `ghapp.pr_create on Strazahq/pay-api` followed by the arguments. A run of identical records folds into its newest row with `2 identical · Show`, and the export and the chain check still read every record of the run. **Load older** reads the 200 records before the oldest one loaded and checks that they join it.

{{< see >}}`Chain verified` and the newest record.{{< /see >}}

{{< fails >}}
`The audit chain is broken at record <seq>: its hash does not match. Records may have been altered or removed. Verify with strazactl audit verify.`
: The console shows this alert, with the number of the first bad record, when a record it loaded fails the check. Run `strazactl audit verify` from a terminal, as the last step shows, and keep the database as it is for the investigation.

`Chain not verified` with `Needs HTTPS or localhost.`
: The browser checks the chain only on a page served over TLS or from localhost. Open the console at an `https://` address, or at `localhost` on the server's own machine.
{{< /fails >}}

## Narrow the records


The **Kind of record** picker narrows the loaded tail to one kind: `All records`, `Decisions`, `Approvals`, `Recording`, `Sentinel alerts`, `Calls and admin changes`, `Revocations`, `Identity`, `MCP servers` or `Policy`. A note under the controls says what the choice covers, such as `What policy decided for each tool call and MCP call, and how each call to an MCP server ended.` for `Decisions`.

The **Outcome** buttons, the search box and the **User** picker search the whole chain on the server instead. Pick **Denied**, type a command, a path, a user or a rule into `Search the whole chain: command, path, user, policy rule`, or pick a person. A name in the **Who** column filters to that person as well. While a search runs, the status line reads `Whole-chain search` and what you searched for, and the count of matches stands beside the filters. A search shows the newest 200 matches at most, and the status line says so when there are more. Search results are not contiguous, so the browser does not re-hash them, and the tail underneath stays verified.

{{< clicks "Audit" "Denied" >}}

{{< see >}}`Whole-chain search` and the denied calls, newest first.{{< /see >}}

## Read one record


Select a row. The sheet is titled with the record's number and type, such as `Record 24 tool call`, and names who, when and the session. For a decision it opens on the outcome, `Denied`, in its color, then the facts the record holds, such as **Harness**, and then the sentence `Decided by policy rule block-recursive-delete in policy standalone-starter:` followed by the reason the agent read. The record holds what the engine knew when it decided.


The record of an admin change opens on what changed, such as `Assigned a role`, and its facts. **Who** names the person or the admin API token that made the change, such as `midpoint`, and the **User** fact names the person the change was about. The record of how a call to an MCP server ended shows **Outcome**, **HTTP status** when the record holds one, **Duration**, **Error** when the outcome is `error` or `unknown`, **Call** and **Role**. **Call** is the number of the call's allowed record, and you select it to open that record. When that record is not in the table, **Call** shows its id instead. The verdict of an allowed call that ended ok shows **Outcome** and **Duration** too, and **Call end** opens the record of how the call ended. The record of the end has no **What ran**, because it holds no arguments.


**What ran** follows, with two views. **Readable** opens first. A shell command reads as its commands, numbered, with the words for how each leads to the next between them, such as `then, only if it succeeded` for `&&` or `its output goes into` for `|`. Each redirection gets its words beside it, such as `errors into output` for `2>&1`. A here-document, such as a python script an agent feeds on its input, shows as its own numbered code block. **Paths named in the command** lists the files and folders the text names, which is what the command names, not proof of what it touched. Every character of the command stays on screen. **Raw** shows the command exactly as the record holds it, line by line, with **Wrap lines** and **Copy command**, and the browser remembers the view you picked last.

When Readable cannot split a command, such as one with a quote that never closes, it reads `Straza cannot split this command into steps:` and why, and shows the command as it ran. Characters that do not show on screen, such as a zero-width space or a right-to-left override, get a warning that names each one and its line, and both views mark them. A command the record cut says how much Straza kept and gives the SHA-256 of the whole command. For a gateway call the view is a table of its arguments, one row each. A harness tool whose record holds its input reads the same way, under the harness's own name of the tool, so a write shows the text it put in the file, shortened when it is long. An older client's record of a file tool holds only its paths, shown from the workspace with `The record holds no file contents.`

{{< shot name="audit-deny" caption="The record of alice's denied `rm -rf`: the outcome, the rule and policy that decided it, and what ran." >}}


A call that names a repository adds a row named by the server's type, such as **Repo**, with the value the call named and its id in the list, as in `id 812345678`, or `not in the repo list` when the list did not hold it. When the object check refused the call, no policy ran, so the sheet shows the sentence the agent read in place of a rule. It starts with `Straza:` and names the tool, and the repository when the call named one. **Roles checked** names the held roles that bind the tool.

The **Chain** line holds the start of the record's hash, **Copy hash** copies it whole, and the verdict of your browser follows, `Hash matches the loaded chain.` A record opened from a search reads `Not verified in this browser.` instead. **The record as stored** is folded, and opens on the whole record. **Copy as JSON** copies it.

## Test the call again


Open the record of a decision on a call, then press **Test this call** at the foot of the sheet. It opens **Test a call** with the person and the call of the record filled in. It answers against the policy version that is live now, and it records nothing. Use it after a policy change to see whether the same call would now get a different answer. On a server that pins its objects, the test carries the record's repository too, unless the record cut a value longer than 512 bytes, and then Test a call asks you to pick the repository. The record of a list or view the gateway served, of a subagent tool or of a harness tool Straza does not classify has no **Test this call**.

{{< shot name="audit-test-this-call" caption="**Test this call** at the foot of a record, under **The record as stored**." >}}

{{< see >}}An **Answer** such as `denied`, with the policy rule that decided it.{{< /see >}}


A denied call that no rule decided, to an MCP server on a person's own machine or of a harness tool Straza does not classify, has **Write a policy rule for this call** at the foot of its sheet. The button shows when your session may write policy. It opens **New policy** with **Which calls** answered, as [Policies]({{< relref "guides/console/policies.md#build-a-policy-with-the-wizard" >}}) shows.

[Simulate a call]({{< relref "guides/write-policy/simulate-and-coverage.md" >}}) covers the same test from the policy side and from the CLI.

## Export or verify the whole chain


**Export loaded rows** downloads the rows of the kind you picked, as `CSV` or as `JSONL`. The JSONL file holds each record as stored. The export covers what the browser has loaded, never the whole chain.

{{< only form="cli" >}}Only `strazactl audit verify` re-hashes every record of the chain, from the first to the head.{{< /only >}}

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit verify
```
{{< /command >}}

{{< see >}}`audit chain intact: 71 records verified`, with the count of your own chain.{{< /see >}}

## Next {.nostep}

- [The sentinel]({{< relref "guides/audit/sentinel.md" >}}) adds verdicts on whole sessions to the chain, under **Sentinel alerts**.
- [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) sends the same records to your SIEM.
- [Evidence and audit]({{< relref "concepts/evidence.md" >}}) explains how the chain is built and what its check proves.
