---
title: FAQ
description: Short answers to the questions people ask first about Straza, each with a link to the page that covers its topic.
pagetype: reference
weight: 45
draft: false
keywords: faq questions ai model offline outage identity manager prompts outputs data leave network telemetry usage relay
---


These are the questions people ask first about Straza. Each answer links the page with the details.

## AI inside Straza


No AI model takes part in a decision today. Straza evaluates your policies from a signed snapshot, and the same input always gives the same result, as [Policies]({{< relref "concepts/policy-model.md" >}}) describes. The optional [classifier]({{< relref "guides/write-policy/classify.md" >}}) is a fixed heuristic with no model, no network and no state. [The sentinel]({{< relref "guides/audit/sentinel.md" >}}) detects by rules, after the fact, and blocks nothing. [What Straza is not]({{< relref "evaluate/what-straza-is.md#what-straza-is-not" >}}) lists what else Straza leaves out.

## When strazad is down


Nothing fails open. In the enterprise profile, governed actions are denied once the cached session token expires, at most five minutes after strazad issued it, because the grace period is zero. The standalone profile adds 15 minutes of grace. A decision that needs the server, such as an approval, is denied within about 4 seconds, and the reason says the security layer is unreachable.

[Working offline]({{< relref "guides/govern-an-agent/enroll-a-machine.md#working-offline" >}}) shows what an agent reads when the grace runs out. [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md#sessions-and-the-client" >}}) lists every bound.

## Straza and your identity manager


Your IGA or Entra ID stays the source of who exists, which roles they hold and who sponsors each AI agent. Straza receives that over SCIM 2.0, or from Entra over Microsoft Graph, and uses it to decide every action. A role assignment reaches a running agent within seconds, or at its next check-in when its push stream is not connected. When a user is deactivated, Straza revokes their sessions.

[Identity and your IGA]({{< relref "evaluate/identity-and-your-iga.md" >}}) explains why your IGA stays the master. [Connect identity]({{< relref "guides/connect-identity/_index.md" >}}) has guides for Entra ID, midPoint, Okta and other SCIM clients.

## Prompts and model outputs


Straza does not filter prompts or model outputs. It decides on an agent's tool calls and commands, and it never sits between the agent and its model. When a PolicySet turns on recording, Straza records the conversation for audit, word for word or with secrets masked.

[Record a conversation]({{< relref "guides/write-policy/capture.md" >}}) turns recording on. [What Straza is not]({{< relref "evaluate/what-straza-is.md#what-straza-is-not" >}}) lists the other non-goals.

## Data that leaves your infrastructure


Decisions happen on the agent's machine or on your strazad. strazad and its clients send no usage data, and none of them checks for updates. Anything else leaves only when your configuration turns it on.

A [Slack]({{< relref "guides/approve/slack.md" >}}) approval card sends Slack the requester, the action and the redacted call preview. For a file, web fetch or subagent call it leaves the preview out.

A push notification to a phone is an envelope with no content. It travels through Apple's or Google's push service, a WebPush or ntfy host you allow, or the Straza relay at `push.straza.ai`. strazad on its own keeps the relay off. The Helm chart, the compose template and the demo stack turn it on, and [The hosted relay]({{< relref "guides/approve/push-and-connectivity.md#the-hosted-relay" >}}) says what it receives. [Outbound connections]({{< relref "reference/ports-and-network.md#outbound-connections" >}}) lists every destination strazad dials and how to turn the relay off.
