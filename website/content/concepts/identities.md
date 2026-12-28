---
title: People, agents and sponsors
description: Who a governed action belongs to, how Straza tells a person from an AI agent, and which person is accountable for an agent.
pagetype: explanation
weight: 60
draft: false
summary: >-
  A person is a human who signs in. An AI agent either runs as its person, as a coding agent
  does, or is its own user with a key instead of a password. A sponsor is the person
  accountable for an agent, and decides its held calls. They come from your IGA,
  Entra ID or an admin on standalone.
noun: [person, agent, sponsor]
keywords: identity person user agent nhi service account sponsor scim usertype agency mode accountable
---


Every governed action belongs to a [session]({{< relref "concepts/machines-and-sessions.md" >}}), and every session belongs to a single user of Straza. That user is a person or an AI agent. The agent rules below also hold for a service account, a technical account that is not an AI agent. A sponsor is the person Straza records as accountable for another user.

## A person


A person is a human user. On enterprise they sign in at your [identity provider]({{< relref "evaluate/identity-and-your-iga.md" >}}), and on standalone strazad signs them in with a password. Only a person can enroll a [machine]({{< relref "concepts/machines-and-sessions.md" >}}), open the console or the self-service page, and decide an [approval]({{< relref "concepts/approvals-model.md" >}}). The admin API refuses an agent's own sign-in. For these rights Straza checks that the user is a person, whatever [roles]({{< relref "concepts/roles-and-access.md" >}}) they have. An admin or approver role assigned to an agent by mistake gives it none of them.


On enterprise Straza refuses a person's sign-in at the identity provider until your IGA has sent that person over SCIM. If Straza takes people from Microsoft Entra ID instead, it creates each person when it first finds them in a role's Entra group. The first admin, named in `oidc.bootstrapAdmin`, needs neither and is created at their first sign-in.

On standalone the first start creates the admin `admin` and prints its password once, and an admin creates everyone else. [Identity and your IGA]({{< relref "evaluate/identity-and-your-iga.md" >}}) explains which system checks what.

## An agent

An agent runs as its person or has its own identity.


| | An agent that runs as its person | An agent with its own identity |
|---|---|---|
| Example | A coding agent such as Claude Code, Codex CLI or Gemini CLI on the person's laptop | A worker in CI, or an agent that runs with no person at the keyboard |
| Who it is in Straza | The person. It has no user of its own | A user of its own, typed agent or service |
| How it proves itself | Through the person's enrolled machine and its key | With its own Ed25519 key that an admin registered, or its own client at your identity provider |
| Whose roles apply | The person's | Its own |
| Who decides a held call when an approve rule names no approver role | The person, or the person's sponsor when they have one | Its sponsor. With no sponsor the call is denied at once |


An agent that runs as its person needs no user of its own. Its sessions carry the person's identity and name the coding tool, so every audit record shows both. Such an agent can reach everything the person can on that machine. By default, a person can therefore decide their own request only with a signature from a phone or browser they enrolled.


An agent with its own identity has no password and uses no browser. The Straza service on the machine where it runs keeps its key or its client secret and checks the agent in at each session start, as [Machines and sessions]({{< relref "concepts/machines-and-sessions.md#an-agent-with-its-own-identity" >}}) explains. Straza registers an agent's key only for an agent and enrolls a machine key only for a person, so neither key works in place of the other.


On enterprise your IGA sends an agent as a SCIM user. Straza stores it as an agent when the user carries the IETF agent extension of SCIM, or when its user type is agent or service. A user sent with neither becomes a person, with everything a person may do. Where Straza takes agents from Entra, it creates them, refuses SCIM writes for them, and takes the sponsor when Entra lists exactly one person.

On standalone an admin creates the agent with its type and then registers its key. [AI agents as identities]({{< relref "guides/connect-identity/nhi-provisioning.md" >}}) shows what your IGA sends.

## A sponsor


A sponsor is the person accountable for an agent, or for another user such as a contractor. Straza stores the sponsor's username on that user. Your IGA sends the sponsor. For a user typed `agent` it can send the manager instead, and Straza makes that manager the sponsor. Straza ignores the manager of a service account.

When an approve rule names no approver role, the request goes to the requester's sponsor. The request keeps the sponsor it was raised with. After a change of sponsor, the agent's next try closes the open request and asks the new sponsor.


A usable sponsor is an active, unlocked person other than the requester. An agent cannot sponsor an agent, because that leaves no person accountable.


When an agent has no usable sponsor and an approve rule names no approver role, Straza denies the call at once, because a request that nobody is told about could only expire. The reason names the cause and the fix. Set the sponsor before the agent goes to work.


A person needs no sponsor. When an approve rule names no approver role, a person with no sponsor decides their own request, and a person with a sponsor waits for that sponsor. A confirm rule always asks the requester, and denies an autonomous agent at once. [Approvals]({{< relref "concepts/approvals-model.md" >}}) covers who decides in full.


These rules are the same whether people sign in with Entra ID, Okta or Keycloak. Straza stores the sponsor name as it arrives and checks it only when a request needs it. If no user has that username, Straza denies the agent's first held call, and the reason says that the sponsor is not known to Straza.

Straza checks a manager when it arrives. It refuses a `PATCH` that names an unknown manager. A create or `PUT` with one is still saved, but Straza keeps the agent's sponsor as it was and logs the warning `SCIM manager not applied`. Have your IGA send the manager first, or send the agent again once the manager exists.

{{< details summary="What your IGA records on each user" >}}

Your IGA, or an admin on standalone, sets these attributes on a user, besides the sponsor. Straza reads them again whenever a session checks in or renews. A [policy]({{< relref "concepts/policy-model.md" >}}) can match on each.

| Attribute | Values |
|---|---|
| User type | `human`, `agent` or `service` |
| Agency mode | `interactive`, `supervised` or `autonomous` |
| Swarm ID | An optional name for a fleet of agents |


SCIM also returns `kind`, either `human` or `nhi`. It is `nhi` only for a user created with the agent extension, by an admin as an agent or service account, or from Entra. If your IGA sent an agent with only its user type, `kind` therefore shows `human`, while Straza still treats it as an agent. To tell people from agents in an access review, read `userType`.
{{< /details >}}

{{< next "concepts/machines-and-sessions.md" >}}
