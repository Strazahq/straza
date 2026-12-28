---
title: Gemini CLI
description: Gemini CLI on this machine hands every tool call to your Straza policy, and you have seen a sample command denied with a reason.
summary: >-
  Gemini CLI passes every tool call to `straza hook` through its BeforeTool event, and the
  Straza background service decides it against a signed policy snapshot. Gemini runs no hooks
  when they are switched off, and it starts no governed session in a folder it does not trust.
  `straza doctor` checks both. An enterprise server requires the managed install by default.
pagetype: how-to
weight: 30
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: An Alpine 3.20 container against a standalone server, as the local user alice enrolled by the device flow, where the SessionStart, BeforeTool deny, allow and no-session payloads and the managed-attestation refusal were fired and the four hook events were read from the server's rendered managed config, while straza install, the doctor's gemini-hooks line and straza uninstall were not run because this box never runs straza install and has no Gemini. On 2026-12-23 the call of the sample command ran in an Alpine 3.20 container against a standalone server that held the demo stack's guardrails
  date: 2026-10-06
  except: straza install, the doctor's gemini-hooks line and straza uninstall, which were not run
applies_to: both
who: The person at the machine where Gemini CLI runs
where: Terminal on that machine
steps: true
keywords: gemini cli hooks enroll install harness
---


You wire Gemini CLI to Straza on the workstation where it runs. At the end, Gemini hands every tool call to Straza before it runs it, and you have seen a sample command denied with a reason.


Before Gemini runs a tool, it passes the call to `straza hook`, which hands it to `straza service`, the Straza background service on the machine, to decide against a signed policy snapshot the service holds. Gemini names the events its own way, such as `BeforeTool` for a tool call. It reads every answer as a strict JSON document on stdout, either `{"decision":"allow"}` or `{"decision":"deny"}` with a reason. Gemini's own settings can also leave a session without hooks, so one step here checks them.

## Before you start {.nostep}


- Gemini CLI on this machine.
- A role whose policy allows your local tools. A fresh enterprise server holds no PolicySet and denies every local tool that no rule allows, so an admin first sets up the role and the PolicySet of [Give agents their local tools]({{< relref "guides/operate/enterprise-shape.md#give-agents-their-local-tools" >}}) and gives you its `developer` role. The seeded `developer` role of the [demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}) is such a role already. A standalone server needs no role, because its seeded `standalone-starter` PolicySet applies to every identity.

## Enroll this machine


Enroll the machine once, as [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md" >}}) shows. The machine is ready for the next step when `straza status` names your identity and `straza doctor` warns only about the session and the wiring. Start Gemini from a shell that exports the same `STRAZA_HOME` as a `straza service` you started yourself, because its hooks look for that service through it. On a machine with a system service or a managed install, the hooks ignore `STRAZA_HOME` and reach the system service. On an enterprise server the service also has to hold your key under its own OS account, as that page explains.

## Install the hook wiring


Run the installer as yourself, on the machine where Gemini runs. It takes no server address. The hooks reach `straza service`, which keeps the server that `straza enroll --server` named.

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
straza install gemini
```
{{< /command >}}

{{< see >}}A line that starts `installed Straza hooks for gemini into`, a line that starts `registered Straza MCP server for gemini in`, and a note on stderr about folder trust, which the next step answers.{{< /see >}}

The installer merges the Straza hook entries into `~/.gemini/settings.json` and registers the `straza mcp` gateway server in the same file. Everything else in it stays as it was. Restart Gemini so it loads the new settings.


{{< details summary="What the installer writes" >}}
The wiring registers `straza hook --harness gemini` on four Gemini events: `SessionStart`, `BeforeAgent`, `BeforeTool` with a `*` matcher, and `AfterAgent`. Together they cover enforcement and conversation recording.
{{< /details >}}


The command above is the user-mode install. A fleet machine takes the managed install instead. So does any machine whose server runs the enterprise profile, because an enterprise server refuses a user-mode session by default. An administrator first installs the Straza package, or the MSI on Windows, because the managed hooks run its binary. Either install works against a standalone server and the demo stack.

{{< command terminal="Terminal" purpose="as an administrator" >}}
```sh
sudo straza install --managed --server https://straza.example.com gemini
```
{{< /command >}}

`--server` names the server that the root-owned layout pins for every user of the machine, and the install refuses to run without it. Use your own address in place of the example. Each person still enrolls once as themselves, so every call is decided and audited as the person who made it. The background service reads that server from the managed layout when a person enrolls, so after an administrator points the layout at another server, each person runs `straza enroll` again, as [Move a machine to another server]({{< relref "guides/govern-an-agent/enroll-a-machine.md#move-a-machine-to-another-server" >}}) shows. It reads the snapshot keys the layout pins each time it fetches a new policy and when it starts.


The managed install registers no `straza mcp` server for Gemini. To use the gateway's tools, each person adds a server named `straza` under `mcpServers` in `~/.gemini/settings.json`, with the full path of the package's `straza` as `command` and `["mcp", "--harness", "gemini"]` as `args`.

| Install | Who can change the wiring | Sessions attest as |
|---|---|---|
| User mode | You | `advisory` |
| Managed | An administrator only. The system settings pin `hooksConfig.enabled = true`, which Gemini ranks above a user's opt-out. A person who points `GEMINI_CLI_SYSTEM_SETTINGS_PATH` at another file starts Gemini with no Straza hook, as [Known limits]({{< relref "security/known-limits.md#a-person-can-start-gemini-cli-without-its-system-settings" >}}) says | `managed`, when the server holds the hashes of its files |

A user-mode hook is advisory, because an agent that can run any command can also turn the hook off. The managed install writes the root-owned layout that the server checks for tampering at every check-in. When Gemini's folder trust is on, a managed install still needs the folder trusted, as the next step shows. [Attestation levels]({{< relref "guides/govern-an-agent/enroll-a-machine.md#attestation-levels" >}}) explains how the server sets the level.

## Check that Gemini runs the hooks


Gemini runs no hooks at all when `hooksConfig.enabled` is `false`. When its folder trust is on, a headless Gemini refuses to start in a folder it does not trust, and an interactive one asks first unless the folder is recorded as untrusted. The user-mode install warns about both in this note:

```text
NOTE: gemini refuses to start headless in an untrusted folder, and runs NO hooks anywhere if hooksConfig.enabled=false; `straza doctor` checks both (gemini-hooks). Trust the working folder inside gemini before relying on governance.
```

Run the doctor in the folder where you use Gemini, so it checks that folder's trust.

{{< command terminal="Terminal" purpose="in the folder where you use Gemini" >}}
```sh
straza doctor
```
{{< /command >}}

{{< see >}}`[ ok ]` on the `gemini-hooks` line.{{< /see >}}

{{< fails >}}
`has no trust record`
: Folder trust is on and this folder is not trusted yet. Open Gemini in this folder once and trust it in its dialog.

`is recorded UNTRUSTED in`
: Gemini records this folder as untrusted. Trust it in Gemini's dialog, or remove its `DO_NOT_TRUST` record from the file the line names.

`hooks are switched OFF`
: A settings file sets `hooksConfig.enabled = false`, and the line names that file. Remove the setting, or use the managed install, which pins it to `true`.

`GEMINI_CLI_SYSTEM_SETTINGS_PATH redirects gemini's system settings to`
: Gemini reads another system settings file than the managed one. Unset the variable, or point it at the managed file.
{{< /fails >}}

## Open a session


Straza decides a tool call inside a session. Gemini opens one with a SessionStart event each time it starts. To check the wiring without Gemini, send that event to the hook by hand.

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
printf %s '{"hook_event_name":"SessionStart"}' | straza hook --harness gemini
```
{{< /command >}}

{{< see >}}`"decision":"allow"` and an `additionalContext` that begins `When Straza denies a tool call`.{{< /see >}}

The model reads that context at the start of each session. [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) quotes it in full.

{{< fails >}}
`attestation level "advisory" is below the required level "managed"`
: The server requires a managed install. Run `sudo straza install --managed --server <server-url> gemini`, as the install step shows.
{{< /fails >}}

## Check a deny and an allow


Send the hook a shell call of a sample command, the way Gemini sends it.

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
printf %s '{"hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":"echo straza-should-block-this"}}' | straza hook --harness gemini
```
{{< /command >}}

{{< see >}}A JSON document with `"decision":"deny"` and the policy's reason. Gemini acts on that field, and the hook exits 0.{{< /see >}}

```text
{"decision":"deny","reason":"Straza: sample command denied by the agent guardrails"}
```


That reason comes from the demo stack's guardrails policy. On a standalone server, the seeded `standalone-starter` PolicySet gives a reason that starts `Straza starter policy:`. On another server, send one your policy denies.


Now send a safe command.

{{< command terminal="Terminal" purpose="on the agent's machine" >}}
```sh
printf %s '{"hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":"git status"}}' | straza hook --harness gemini
```
{{< /command >}}

{{< see >}}`{"decision":"allow"}`{{< /see >}}

A standalone server allows the command too, because its default allows a local tool that no rule matches. Both decisions land in the session's audit trail.

{{< fails >}}
`Straza: no active Straza session. Restart the session so straza can check in`
: No session is open on this machine. Send the SessionStart event of the step before, or restart Gemini.
{{< /fails >}}

## Remove the wiring {.nostep}


Run `straza uninstall gemini` to remove the hook entries and the MCP registration. It leaves the rest of your settings intact. A managed install comes off with `sudo straza uninstall --managed gemini`, which leaves the `hooksConfig.enabled = true` pin in place.

## When a hook seems silent {.nostep}


On Gemini the usual cause is folder trust or the hooks switch. Run `straza doctor` in the working folder and read its `gemini-hooks` line. Straza fails closed, so a missing snapshot or a background service that does not answer denies with a reason and never lets a call through.


When the server cannot be reached, the service keeps deciding for the offline grace and then denies, as [Working offline]({{< relref "guides/govern-an-agent/enroll-a-machine.md#working-offline" >}}) explains.

## When Gemini CLI adds a tool {.nostep}


When a Gemini CLI release adds a tool that neither this Straza client nor your strazad knows yet, the hook sends the tool as `other` with its own name and its input. Its audit record keeps that input unmasked in `arguments`, shortened above 8 KiB, so it can hold a secret the tool takes. An enterprise server denies it with a reason that names the tool and the rule that allows it, and a standalone server allows it by default. An admin allows, holds or denies exactly that tool with a rule of `tools: [other]` and `toolNames: {allow: [<name>]}`, with no Straza release, as [Harness tools by name]({{< relref "reference/policyset-grammar.md#harness-tools-by-name" >}}) shows. A later strazad puts the tool into its kind, and the rule keeps governing it.

{{< details summary="Write the rule in the console" >}}

In Policies, the **Denied by default** view lists the tool when a call to it was denied in the last 24 hours. **Write a policy rule** on its row opens **New policy** with **Harness tool** and the tool's name answered under **Which calls**, and the wizard writes the same rule, as [Policies]({{< relref "guides/console/policies.md#read-the-policy-list" >}}) shows.
{{< /details >}}

## Next {.nostep}


- [Write your first deny]({{< relref "guides/write-policy/first-deny.md" >}}) turns one dangerous command into a deny with your own reason.
- [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) lists every answer the model can get from Straza.
- To keep a credential out of an agent's reach, put its server behind the gateway, as [Any MCP client]({{< relref "guides/govern-an-agent/any-mcp-client.md" >}}) shows. For an agent whose harness has no hook, use the sandbox image of [Hookless processes]({{< relref "guides/govern-an-agent/hookless-processes.md" >}}). [The trust model]({{< relref "evaluate/security-model.md" >}}) says what each of them holds against.
