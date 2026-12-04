---
title: Roadmap
description: Say what the latest Straza release added, what is confirmed for the next two months and what is planned after that.
pagetype: reference
weight: 10
draft: false
keywords: roadmap planned next estimate month entra agent id cursor teams passkeys mcp prompts resources linux repositories authenticode cells kubernetes operator strazalytics analytics statistics approver app readable requests f-droid android windows wsl2 openapi rest api redesign iphone
# The board's stage bar is this page's outline, so the page has no rail and
# no "On this page" fold.
outline: false
# The roadmap board above the tables. A stage names the ## heading of its
# table. Each lane lists the features of one area by their names in the
# tables. A feature no lane lists shows in a lane named Other.
board:
  stages:
    - heading: New in 2.4.0
      label: "2.4.0"
      note: this release
    - heading: December 2026
      label: December 2026
      short: December
      note: confirmed
    - heading: January 2027
      label: January 2027
      short: January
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
        - Approval of the exact call
        - Confirm a new device
        - Approver certificate rotation
        - Readable requests on the phone
        - Pinned connections
        - Microsoft Teams approvals
        - AI agents as approvers
        - Approver app on F-Droid
        - Approver app redesign
    - id: gateway
      label: Gateway and MCP
      items:
        - MCP server from an OpenAPI file
        - MCP revision 2026-07-28
        - MCP prompts and resources
        - Signed app manifests
        - Egress allowlist per MCP server
        - MCP sign-in on the gateway
        - A2A
    - id: analytics
      label: Analytics
      items:
        - Call outcomes
        - Overview over 7 and 30 days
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


Only confirmed work carries a month, and only for the next two months. A month is an estimate, and each release dates the next two months again. Everything else is planned and has no month yet.

{{< roadmap-board >}}

## New in 2.4.0


| Feature | What you get |
|---|---|
| Call outcomes | Each tool call that the gateway sends to an MCP server gets a second audit record when it ends. That record holds the outcome and the duration. |
| Overview over 7 and 30 days | The console's Overview covers the last 7 and 30 days. It shows approval requests by how they ended and calls by MCP server. |
| Approval of the exact call | When an approver allows a file, web fetch or subagent call, the approval covers only the call they saw. |
| Readable requests on the phone | The approver app names the kind of request, the MCP server and the tool. It shows simple arguments of an MCP tool call as a table, with the raw text one switch away. |
| Approver app redesign | The approver app on iPhone and Android has a new look: two lists with tabs at the bottom, and a clearer decision screen. |

## December 2026


| Feature | What you get | Status |
|---|---|---|
| Confirm a new device | Once you have paired a phone, a new phone or browser can approve only after you allow it in the Straza app on the paired phone. This narrows a [known limit]({{< relref "security/security-model.md#known-limits" >}}). | <span class="chip next">designing</span> |

## January 2027


| Feature | What you get | Status |
|---|---|---|
| Token usage | Each recorded turn gains the model and its token usage. | <span class="chip idea">planned</span> |
| Strazalytics | Statistics per agent, machine and MCP server: calls, denials, approval times and failures. It runs as a separate, optional service that reads Straza's event stream. | <span class="chip idea">planned</span> |
| MCP server from an OpenAPI file | A helper drafts a tool file from your OpenAPI file. You review it, and Straza serves its operations as MCP tools, listed by role, decided by policy and recorded like any other tool. | <span class="chip idea">planned</span> |
| Linux package repositories | apt and dnf repositories with a signing key, so a machine updates the Straza client like any other package. | <span class="chip idea">planned</span> |
| Signed Windows installer | The MSI and the Windows binaries carry an Authenticode signature. | <span class="chip idea">planned</span> |
| Pinned connections | A client pins the server's TLS key at enrollment and refuses any other, and a device-bound certificate adds to attestation. | <span class="chip next">designed</span> |
| MCP revision 2026-07-28 | The gateway speaks the current MCP revision to clients and servers. | <span class="chip next">designed</span> |
| MCP prompts and resources | The gateway governs prompts and data resources as it governs tools: listed by role, decided by policy and recorded. | <span class="chip next">designed</span> |

## Planned


These items are accepted and have no month yet. Each gets one when it is confirmed for the next two months.

| Feature | What you get | Status |
|---|---|---|
| Passkeys | A deployment that uses Straza as its own identity provider signs people in without passwords. | <span class="chip idea">planned</span> |
| Approver certificate rotation | A rotated server certificate announces its successor, so enrolled phones keep working without a new enrollment. | <span class="chip next">designed</span> |
| Approver app on F-Droid | The Android approver app is also published on F-Droid. | <span class="chip idea">planned</span> |
| Signed app manifests | A server manifest installs only when its publisher's signature verifies. | <span class="chip idea">planned</span> |
| Egress allowlist per MCP server | Each governed MCP server reaches only the hosts you list. | <span class="chip idea">planned</span> |
| Git for Codex CLI and Gemini CLI | Git through a Straza grant works in Codex CLI and Gemini CLI as it does in Claude Code, inside their sandboxes on Windows too. | <span class="chip idea">planned</span> |
| Cells | Independent deployments, each with its own database and event spine, under one IGA tool, for residency, a regulated business unit or size. | <span class="chip next">designed</span> |
| Kubernetes operator | Custom resources make a cell declarative, so access and policy come from configuration, as MCP servers already do. | <span class="chip idea">planned</span> |
| Full lifecycle of autonomous agents | An AI agent's identity is bound to its workload, with attestation of the image each session ran in. Creating and retiring an agent from your IGA tool already works. | <span class="chip idea">planned</span> |
| Microsoft Teams approvals | A person decides a held call in Teams, as they can in Slack today. | <span class="chip idea">planned</span> |
| Agents inside WSL2 | An agent a person starts inside WSL2 is governed by the Straza service on Windows, as an agent on Windows itself is. | <span class="chip idea">planned</span> |
| Cursor | Cursor joins Claude Code, Codex CLI and Gemini CLI under the harness hooks. | <span class="chip idea">planned</span> |
| Your own Claude Code managed settings | The managed settings your organisation sets for Claude Code are merged with the ones Straza writes, so adding your own keeps the machine governed. | <span class="chip idea">planned</span> |
| MCP sign-in on the gateway | An MCP client connects to the gateway with its address and a sign-in in the browser, so a hosted chat or a machine without the Straza client can use governed MCP servers. It is off unless you turn it on, and the Straza client stays the default. | <span class="chip idea">planned</span> |
| A2A | Straza decides and records calls between agents over the A2A protocol, as it does tool calls. | <span class="chip idea">planned</span> |
| AI agents as approvers | A rule can name an AI agent as a decider of a held call. It is off unless a policy turns it on, and the record names the agent that decided. | <span class="chip idea">planned</span> |
| AI classifier | A rule can send a call to a model you run, which answers allow or deny with a reason. It is off unless a policy turns it on, and the built-in check with no model stays the default. | <span class="chip idea">planned</span> |

## How to read this page


Designed means a written design exists, and planned means the work is accepted and waits for its design. Every item gets a written design before code, and each lands whole with its tests and the pages that describe it. When an item ships, it moves to the [changelog]({{< relref "project/changelog.md" >}}) and leaves this page.
