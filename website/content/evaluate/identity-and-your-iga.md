---
title: Identity and your IGA
description: What your identity provider, your IGA and Straza each decide, and how the first admin signs in.
pagetype: explanation
weight: 40
draft: false
summary: >-
  Your identity provider authenticates people. Your IGA is the source of people,
  agents, sponsors and role membership, and sends them to Straza over SCIM. Straza
  defines the roles and decides what each role may do on each call. On standalone,
  strazad signs people in and an admin creates people and agents in Straza.
noun: [idp, iga]
keywords: identity provider iga scim sign-in provisioning first admin break-glass bootstrap entra okta keycloak midpoint
---


The table shows who answers each question and where it runs.

| The question | Who answers it | Where it runs |
|---|---|---|
| Whether this is really the [person]({{< relref "concepts/identities.md" >}}) | Your identity provider, such as Entra ID, Okta or Keycloak | Your cloud tenant or your own server, where the person signs in |
| Who exists, which [roles]({{< relref "concepts/roles-and-access.md" >}}) each holds, and who sponsors each [agent]({{< relref "concepts/identities.md#an-agent" >}}) | Your IGA, such as midPoint or Okta, or any SCIM 2.0 system | Your own server or tenant, which sends each change to strazad over SCIM |
| What each role may do, on each call | Straza | The Straza server, strazad, for calls to [MCP servers]({{< relref "concepts/mcp-apps-and-the-gateway.md" >}}), and the Straza service on each enrolled machine for local tools |


On the standalone profile, Straza answers every question itself. strazad signs people in with a password, and an admin creates people and agents and sets their roles and sponsors.


Straza leaves sign-in and provisioning to your systems because your IGA already runs the joiner, mover and leaver processes and the certification campaigns. A second directory would create offboarding gaps. By default, an enterprise server has nobody to govern until users arrive over SCIM, the admin API or Entra.

## Sign-in at your identity provider


strazad trusts one identity provider over OpenID Connect. People sign in there in a browser to enroll a machine or open the console, so Straza holds no password for them and your provider's second factor applies. While that provider is down, strazad starts and runs, but only the emergency sign-in works.


With every provider, Straza verifies the token, then looks the person up among its own users. By default, a sign-in on enterprise creates no user, so Straza refuses a person your IGA has not sent yet.


Disabling a person at the identity provider only blocks their next sign-in. Their enrolled machines keep checking in with the machine key until the enrollment expires, by default seven days after the sign-in that created it. A deactivation from your IGA ends their sessions, so a leaver flow needs both. Where Entra owns people, a disable there ends them too.

## Provisioning from your IGA


Your IGA sends people, agents, sponsors and role membership to strazad over SCIM 2.0, with an admin API token that an admin mints for it. [midPoint]({{< relref "guides/connect-identity/midpoint.md" >}}) sends people and AI agents, and [Okta]({{< relref "guides/connect-identity/okta.md" >}}) sends people and their role membership. [Any other SCIM 2.0 system]({{< relref "guides/connect-identity/generic-scim.md" >}}) can do the same. Provisioning works with any identity provider, Entra ID included.

{{< details summary="People from Entra instead of SCIM" >}}
Straza can also take people from Microsoft Entra ID over Microsoft Graph, through the [role groups in Entra]({{< relref "guides/connect-identity/entra-role-groups.md" >}}). Entra then owns every person: Straza creates a member of a role's group, a disable in Entra ends the person's sessions, and Straza refuses to create or change people over SCIM. Your IGA still sends agents and role membership.
{{< /details >}}


A deactivation over SCIM triggers the [kill switch]({{< relref "concepts/machines-and-sessions.md#the-kill-switch" >}}). Straza revokes every session of that user and removes their machine enrollments, approver devices, agent key and own credentials on MCP servers. A SCIM delete only deactivates the user.

## What your IGA can and cannot do


Straza defines the roles, and your IGA assigns them. Straza refuses a SCIM request to create or delete a role, and the error says roles are made in Straza. Each role appears in your IGA as a SCIM group, and group membership is the role assignment.

The group also carries a read-only block that says what the role covers: its kind, the servers and tools it reaches, the [objects]({{< relref "concepts/objects.md" >}}) it covers on each server, and the [policies]({{< relref "concepts/policy-model.md" >}}) that name it. A certifier reads it beside the members, so a review shows what the role grants and who holds it. Someone who holds the role only through [a role group in Entra]({{< relref "guides/connect-identity/entra-role-groups.md" >}}) is not among those members.


Your IGA decides who holds every role, straza-admin included, so its token can make anyone an admin. Restrict there who may assign straza-admin.

The break-glass admin is a local emergency account on every server. SCIM does not expose it, so no reconciliation can disable it or remove its role.

## The first admin on enterprise


On a new enterprise server, nobody can sign in until your IGA has sent them, and your IGA needs a token that only an admin can mint. You set up the first admin once, from the break-glass account or `oidc.bootstrapAdmin`.


The first start creates the break-glass admin with no password. Run `strazad break-glass set-password` on the server host, which sets one and prints it once on your terminal. Then choose Emergency sign-in on the console's sign-in card. It opens Straza's own sign-in page, for this account only.


Alternatively, set `oidc.bootstrapAdmin` to your own username at the identity provider before strazad starts. Your first sign-in there makes you an admin and creates your user if your IGA has not sent it. The setting acts only on a sign-in the identity provider checked, and only while no account but break-glass has a straza-admin assignment. An expired assignment still counts.

Next, mint the token for your IGA and connect it. From then on, your IGA decides who holds each role. [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md" >}}) covers the break-glass account and its recovery.

{{< details summary="How a sign-in finds its user" >}}

Straza first looks for a user with the token's subject, but no user carries it unless your IGA sent it as `externalId`. When none does, Straza matches the token's `preferred_username` to the `userName` your IGA sent, in any upper and lower case, and records the subject on that user. If that user is already linked to another subject, Straza refuses the sign-in and names the user in the refusal and its audit record. So a second account with the same name at the provider cannot take the user over.

An account named break-glass at the identity provider is refused on every sign-in, because the name belongs to the local emergency admin.


When strazad's issuer is one Entra ID tenant's v2.0 issuer, Straza looks for the person's object ID, the token's `oid`, before the subject, and records the object ID when it links a user. A user it finds by the subject gets the object ID in place of the subject, with one audit record. Entra's own SCIM provisioning sends `mailNickname` as `externalId` by default, so set it to send the object ID instead, as the [Entra ID login]({{< relref "guides/connect-identity/entra-login.md" >}}) guide shows.
{{< /details >}}

{{< details summary="What protects the break-glass admin" >}}

The break-glass admin exists on every server in either profile. Straza refuses to deactivate, lock or delete it or to remove its admin role. Each interactive sign-in as this account writes a login record to the audit chain and an alarm to strazad's log. If strazad starts and finds it without its admin role, it assigns the role again.
{{< /details >}}

{{< next "evaluate/try-it-on-the-demo-stack.md" >}}
