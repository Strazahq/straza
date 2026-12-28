---
title: Roadmap
description: What the latest Straza release added, what is confirmed for the next two months and what is planned after that.
pagetype: reference
weight: 10
draft: false
keywords: roadmap planned next estimate month cursor teams passkeys mcp prompts resources linux repositories authenticode cells kubernetes operator strazalytics analytics statistics approver app f-droid android windows wsl2 openapi rest api safer upgrades database migration transaction transcripts conversation february
# The board's stage bar is this page's outline, so the page has no rail and
# no "On this page" fold.
outline: false
# The roadmap board above the tables. A stage names the ## heading of its
# table. Each lane lists the features of one area by their names in the
# tables. A feature no lane lists shows in a lane named Other.
board:
  stages:
    - heading: New in 2.6.0
      label: "2.6.0"
      note: this release
    - heading: January 2027
      label: January 2027
      short: January
      note: confirmed
    - heading: February 2027
      label: February 2027
      short: February
      note: confirmed
    - heading: Planned
      label: Planned
      note: no month yet
  lanes:
    - id: identity
      label: Identity
      items:
        - Passkeys
    - id: approvals
      label: Approvals and devices
      items:
        - Confirm a new device
        - Approver certificate rotation
        - Pinned connections
        - Microsoft Teams approvals
        - AI agents as approvers
        - Approver app on F-Droid
    - id: gateway
      label: Gateway and MCP
      items:
        - Files through a REST API
        - MCP revision 2026-07-28
        - MCP prompts and resources
        - Signed app manifests
        - Egress allowlist per MCP server
        - MCP sign-in on the gateway
        - A2A
    - id: analytics
      label: Analytics
      items:
        - Transcripts by conversation
        - Token usage
        - Strazalytics
    - id: clients
      label: Clients and packages
      items:
        - Linux package repositories
        - Signed Windows installer
        - Git for Codex CLI and Gemini CLI
        - Agents inside WSL2
        - Cursor
        - Your own Claude Code managed settings
    - id: policy
      label: Policy
      items:
        - AI classifier
    - id: fleet
      label: Fleet
      items:
        - Cells
        - Kubernetes operator
        - Full lifecycle of autonomous agents
  needs:
    - item: MCP prompts and resources
      waits_on: [MCP revision 2026-07-28]
---


Only work confirmed for the next two months has a month here. The month is an estimate, and each release sets the next two months again. Everything else stands under Planned, without a month.

{{< roadmap-board >}}

## New in 2.6.0


| Feature | What you get |
|---|---|
| Files through a REST API | An agent sends a file through a REST API server, for example an app bundle to Google Play. When the tool needs approval, the approver sees its name, type, size and the start of its SHA-256. [Send a file]({{< relref "guides/serve-mcp-apps/send-a-file.md" >}}) shows how. |
| Confirm a new device | Once you have paired a phone, a new phone or browser can approve only after you allow it in the Straza app on the paired phone. That phone needs build 39 or later of the app, and until the stores carry it, a new device approves at once. This narrows a [known limit]({{< relref "security/security-model.md#known-limits" >}}). |
| Transcripts by conversation | The Transcripts page lists agents and people with their conversations, and the lists work in a fleet of 10,000 agents. You filter by sponsor, harness, machine and folder, and you read each conversation with its tool calls between the prompt and the reply. |

## January 2027


| Feature | What you get | Status |
|---|---|---|
| Token usage | Each recorded turn shows its model and its token usage. | <span class="chip idea">planned</span> |
| MCP revision 2026-07-28 | The gateway speaks the current MCP revision to clients and servers. | <span class="chip next">designed</span> |
| Pinned connections | At enrollment the client pins the server's TLS key, and it refuses any other. A certificate bound to the device adds to attestation. | <span class="chip next">designed</span> |
| Linux package repositories | A machine updates the Straza client like any other package, from signed apt and dnf repositories. | <span class="chip idea">planned</span> |

## February 2027


| Feature | What you get | Status |
|---|---|---|
| MCP prompts and resources | The gateway governs prompts and data resources as it governs tools: listed by role, decided by policy and recorded. | <span class="chip next">designed</span> |
| Strazalytics | Statistics per agent, machine and MCP server: calls, denials, approval times and failures. It runs as a separate, optional service that reads Straza's event stream. | <span class="chip idea">planned</span> |
| Signed Windows installer | The MSI and the Windows binaries carry an Authenticode signature. | <span class="chip idea">planned</span> |

## Planned


Each of these accepted items gets a month when it is confirmed for the next two months.

| Feature | What you get | Status |
|---|---|---|
| Passkeys | A deployment that uses Straza as its own identity provider signs people in without passwords. | <span class="chip idea">planned</span> |
| Approver certificate rotation | Straza announces the next server certificate to enrolled phones, so a rotation needs no new enrollment. | <span class="chip next">designed</span> |
| Approver app on F-Droid | The Android approver app is also published on F-Droid. | <span class="chip idea">planned</span> |
| Signed app manifests | A server manifest installs only when its publisher's signature verifies. | <span class="chip idea">planned</span> |
| Egress allowlist per MCP server | Each governed MCP server reaches only the hosts you list. | <span class="chip idea">planned</span> |
| Git for Codex CLI and Gemini CLI | Git through a Straza grant works in Codex CLI and Gemini CLI as it does in Claude Code, inside their sandboxes on Windows too. | <span class="chip idea">planned</span> |
| Cells | You run independent deployments under one IGA tool, each with its own database and event bus, for data residency, a regulated business unit or size. | <span class="chip next">designed</span> |
| Kubernetes operator | You describe a cell in custom resources, so its access and policy come from configuration, as MCP servers already do. | <span class="chip idea">planned</span> |
| Full lifecycle of autonomous agents | An AI agent's identity is bound to its workload, with attestation of the image each session ran in. Creating and retiring an agent from your IGA tool already works. | <span class="chip idea">planned</span> |
| Microsoft Teams approvals | A person decides a held call in Teams, as they can in Slack today. | <span class="chip idea">planned</span> |
| Agents inside WSL2 | An agent a person starts inside WSL2 is governed by the Straza service on Windows, as an agent on Windows itself is. | <span class="chip idea">planned</span> |
| Cursor | Straza governs Cursor through its hooks, as it governs Claude Code, Codex CLI and Gemini CLI. | <span class="chip idea">planned</span> |
| Your own Claude Code managed settings | The managed settings your organisation sets for Claude Code are merged with the ones Straza writes, so adding your own keeps the machine governed. | <span class="chip idea">planned</span> |
| MCP sign-in on the gateway | An MCP client connects to the gateway with its address and a sign-in in the browser, so a hosted chat or a machine without the Straza client can use governed MCP servers. It is off unless you turn it on, and the Straza client stays the default. | <span class="chip idea">planned</span> |
| A2A | Straza decides and records calls between agents over the A2A protocol, as it does tool calls. | <span class="chip idea">planned</span> |
| AI agents as approvers | A rule can name an AI agent as a decider of a held call. It is off unless a policy turns it on, and the record names the agent that decided. | <span class="chip idea">planned</span> |
| AI classifier | A rule can send a call to a model you run, which answers allow or deny with a reason. It is off unless a policy turns it on, and the built-in check with no model stays the default. | <span class="chip idea">planned</span> |

## How to read this page


Designed means a written design exists. Planned means the work is accepted and awaits its design. No code starts without one, and each item lands whole with its tests and docs pages. When an item ships, it moves to the [changelog]({{< relref "project/changelog.md" >}}), and the first table keeps it until the next release.
