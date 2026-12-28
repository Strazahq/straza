---
title: Credentials
description: Whose credential a call to an MCP server carries, and why the agent never holds it.
pagetype: explanation
weight: 90
draft: false
summary: >-
  A server that needs a credential checks it on every call, and the agent never holds it. The gateway
  adds the credential the server declares, either the server's own secret, which Straza stores, or
  the caller's own token or sign-in. Straza uses a separate listing credential only on its own call
  that lists a server's objects.
noun: [server, credential]
keywords: credential secret token sign-in oauth listing gateway injection upstream sponsor
---


A credential is the secret that an [MCP server]({{< relref "concepts/mcp-apps-and-the-gateway.md" >}}) checks before it answers a call. Straza stores it, or gets or signs a short-lived token that it keeps only in memory. The gateway adds the credential to a call only after the call is decided. A server that runs as a process gets its secret earlier, when it starts.

## Why the agent never holds it


Straza does not hand the credential to an [agent]({{< relref "concepts/identities.md" >}}) and trust the agent's machine to use it well. The model can read, print and send any credential on that machine, and no hook on an open machine can stop a process that already holds one. Because the secret stays on the gateway, calls through the gateway stay governed even when the controls on the agent's machine fail.


This protection covers only calls that pass through the gateway. An agent that has its own route or its own credential to a server can skip the gateway, so remove those routes when you deploy. [Deployment best practices]({{< relref "guides/operate/best-practices.md" >}}) shows how on Kubernetes.

## Whose credential a call carries


The server's manifest declares which credential it needs, and the gateway resolves it for each call from the session that makes it.

| The server needs | The call carries | Who puts it in Straza |
|---|---|---|
| Nothing | No credential | Nobody |
| One shared secret | The server's own secret, or the override of the [role]({{< relref "concepts/roles-and-access.md" >}}) that allowed the call | An admin of the server |
| A short-lived token, on a REST API server | A token that Straza gets at the API's token address with the server's stored client secret or private key, or with the override of the [role]({{< relref "concepts/roles-and-access.md" >}}) that allowed the call | An admin of the server |
| A short-lived token, for a REST API without a token address | A token that Straza signs itself with the server's stored private key | An admin of the server |
| Each person's own token | The caller's own token | Each person, once, on their self-service page or from a terminal |
| Each person's own sign-in | The caller's own sign-in at a provider an admin registered | Each person, once, in a browser |


On the demo stack, the server postgres takes one shared secret. The gateway sends it to adaptive-pg-mcp as a bearer header on every call. All its callers reach the database as the same identity, and only Straza's records tell them apart.

To store a shared secret, follow [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}). To set up tokens and sign-ins, follow [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}).


A remote server or a REST API server gets a shared secret as a header, and a server that runs as a process gets it in its environment. Each caller's own token or sign-in works only with a remote server or a REST API server, because a process runs as one identity for all callers.


On a server that takes each caller's own credential, Straza denies a person who has none, and a person never falls back to another credential. For an agent with none of its own, the manifest decides what happens:

- Straza refuses the call.
- The call runs on the credential of the agent's [sponsor]({{< relref "concepts/identities.md" >}}), once the sponsor has allowed it.
- The call runs on the server's shared secret.
- On a sign-in server only, the call runs on a token that the agent's own client gets at the provider.

The [audit record]({{< relref "concepts/evidence.md" >}}) of each call names the credential it used and whose it was, so you can tell an agent on its sponsor's account from the sponsor's own calls.

## Where it is kept and who can see it


Straza encrypts each stored credential with its key-encryption key and stores it only in that form. The encrypted credentials also stay in memory, so a call never reads the database. Straza decrypts one only when it needs the value, such as for a call or to renew a sign-in. No API response ever carries the value. You recognize a stored secret by its fingerprint, the first four hex characters of its SHA-256.


The agent's own Straza session token never reaches the server, because the gateway never forwards a client's authorization header. When a call needs a credential and none can be found, the gateway denies the call and says who stores one. It never calls the server without the credential. You must still trust the server, because it receives the credential and decides what it answers.

## The listing credential


A server with pinned [objects]({{< relref "concepts/objects.md" >}}) can need another stored secret, the listing credential. To offer you a list of objects to pick from, Straza calls the server's list tool itself, in the background, with no person's session behind the call. A server that checks a credential on every call wants one on that call too.

The listing credential is a second token for the server's MCP endpoint, which the server accepts for its list tool only. It is neither the token of the service behind the server nor a database password. A GitHub App server such as ghapp keeps the App's key, and adaptive-pg-mcp keeps its own database logins.

You make the value, put it in the server's config, and give Straza the same value in the field **Listing credential** on the server's Overview, where **Generate** can make the value for you to copy into the config first. A server that takes no credential needs no listing credential, and Straza lists it without one.

Straza sends the listing credential only on the listing call and the MCP session it opens for that call. The listing never falls back to another secret. The listing credential stays apart from the server's own secret, because that secret travels on agents' calls. On the demo stack, every tool call to postgres carries the server's own secret, and only Straza's call to `list_databases` carries the listing credential.


No person stands behind the listing credential, so a server should accept it only on its list tool. A server that also accepted it on its write tools would let that credential bypass every role.

## Straza's own credentials


The keys and session tokens that prove who is calling Straza itself are separate from the credentials of the servers behind the gateway. [Credentials and sessions]({{< relref "security/credentials-and-sessions.md" >}}) follows them from enrollment to revocation.

{{< details summary="What an expert asks about credentials" >}}

For a server with a shared secret, the gateway uses the override on the role that allowed the call, or the server's own secret when that role has none. On a server with pinned objects, the role that allowed the call is the first role by name that covers it. The health check uses the server's own secret, or the first role override by name when there is none. A command or oci server runs on that same secret for every call.

Straza never uses a secret that you stored for another credential type. It refuses the call, as [Switch the credential type]({{< relref "guides/serve-mcp-apps/credentials.md#switch-credential-type" >}}) shows.


Straza does not contact a server that takes a shared secret until you store the secret. Until then, a new remote server lists no tools, and a server that runs as a process does not start. A REST API server lists the tools of its manifest from the start, but Straza refuses each call.


When a person's own token or sign-in has expired or cannot be decrypted, the gateway denies the call and never falls back to another credential. Each person's token is encrypted with the same key as every other credential, because the gateway must decrypt it for an agent's calls while the person is away.


Nobody can finish a sign-in for an agent, because a sign-in finishes in a browser that is signed in to Straza as a person. An agent on a sign-in server therefore runs on its sponsor's sign-in, a shared secret, or its own client.


When [your IGA]({{< relref "evaluate/identity-and-your-iga.md" >}}) deactivates a person, Straza deletes that person's own tokens and sign-ins. If the person becomes active again, they connect those servers again.


Straza stores a manifest unencrypted in the database and its backups, and masks values only when it shows one. Its scan refuses a manifest with a new secret, but it can miss a secret or only warn about it. Put every secret in a stored credential instead.
{{< /details >}}

{{< next "concepts/evidence.md" >}}
