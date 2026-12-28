---
title: Turn a REST API into an MCP server
description: Serve a REST API such as Microsoft Graph to agents as an MCP server, so that Straza makes each request and no agent holds the API's key.
summary: >-
  A REST API server is an MCP server whose tools you review in one document. Each tool is one
  HTTPS request that Straza makes itself, with a credential the agent never sees. A role decides
  who has a tool. A call that runs leaves an allow record and an outcome record, with the API's
  HTTP status when one came back.
pagetype: how-to
weight: 15
draft: false
tested:
  version: v1.0.0-2386-g4dad55fce
  platform: A Straza server in Docker with Postgres, an agent on a Linux VM, and Microsoft Graph in an Entra test tenant, with strazactl on an admin API token
  except: the publish dialog under Drafts, read from the console's source, while the run published as a signed-in person through the console's API
  date: 2026-12-14
applies_to: both
keywords: rest api openapi microsoft graph service token client secret import app store connect private key signed token jwt
who: Admin
where: strazactl, the console, and the agent's machine
steps: true
---


Say an agent should read the users of your Microsoft 365 tenant, and you do not want an Entra app's client secret on the agent's machine. You add Microsoft Graph to Straza as a REST API server, pick the operations that become tools and store the client secret in Straza once. The agent calls `msgraph__users.user.ListUser`. Straza checks the call, gets a token from Entra with the secret, sends the HTTPS request to Graph and hands the answer back. The agent never sees the secret or the token.

## When to use it {.nostep}


Use a REST API server when the API speaks JSON or form fields over HTTPS and you have no MCP server for it that you trust with the key. Agents get exactly the tools a person reviewed, and a change to the vendor's API reaches them only when you change the document. strazactl writes the document from an OpenAPI file of up to 64 MiB, and the Add MCP server wizard takes a file of at most 1 MiB.


A tool can [send a file]({{< relref "guides/serve-mcp-apps/send-a-file.md" >}}) from the agent's machine, also to an address the API hands out.


Straza does not do the following. For such an API, run a program of your own as a remote MCP server, as [Add a server]({{< relref "guides/serve-mcp-apps/add-a-server.md" >}}) shows.

- Downloads of files, uploads split over several addresses, GraphQL, XML bodies or webhooks.
- Client certificates, session logins or requests signed per call, as AWS signs them.
- Keys in the query, or a second key beside the server's credential.
- Plain http, except to strazad's own host, written as `localhost`, `::1` or an address in 127.0.0.0/8, while `apps.allowLoopbackUpstreams` is on. It is on by default under standalone and off under enterprise. Put an API in your network behind an https address.
- Entra's private key sign-in. The private key form of the server's own token signs its request as Google expects, so for Entra you store a client secret.
- More than 200 tools or 512 KiB of document in one server. Split a large API into several servers.
- Operations on a second host. The import leaves out an operation that names its own server address.

## Before you start {.nostep}


- An app registration in Entra with the application permission `User.Read.All`, admin consent for it and one client secret. Note the tenant id and the application's client id.
- A console login with the role `straza-global-mcp-admin` or the scope `apps:write`, to publish the server.
- An AI agent enrolled with Straza, here `lab-straza-born-agent` on a Linux VM.
- strazactl on an admin API token with the scopes below, or `full`.

{{< details summary="The scopes strazactl needs" >}}
| Command | Scopes |
|---|---|
| `strazactl apps import --openapi` | None |
| `strazactl drafts create` | `drafts:write` and `apps:read` |
| `strazactl apps secret set` | `apps:write` and `apps:read` |
| `strazactl roles create` | `identity:write` |
| `strazactl assign` | `identity:write` and `identity:read` |
| `strazactl audit tail` | `audit:read` |
{{< /details >}}

## Download `openapi.yaml`


Download Graph's OpenAPI file:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
curl -LO https://raw.githubusercontent.com/microsoftgraph/msgraph-metadata/master/openapi/v1.0/openapi.yaml
```
{{< /command >}}

The file held about 43 MiB, too large for the wizard, so strazactl reads it on your machine.

## Pick the operations


List the read operations under Graph's tag `users.user`:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps import --openapi openapi.yaml --list --tag users.user --method GET --name msgraph
```
{{< /command >}}

```table
METHOD  PATH                                             TOOL                                   ACCESS  TAGS
GET     /users                                           users.user.ListUser                    read    users.user
GET     /users(userPrincipalName='{userPrincipalName}')  users.user.GetUserByUserPrincipalName  read    users.user
GET     /users/$count                                    users.GetCount-ee47                    read    users.user
GET     /users/{user-id}                                 users.user.GetUser                     read    users.user
4 operations can be tools, and 0 are left out.
```

In `ACCESS`, a GET is `read`, a DELETE `destructive` and every other method `write`. An agent sees the server's and the tool's name joined, as `msgraph__users.user.ListUser`, in at most 64 characters, so the import cuts a tool name to fit. With `--name msgraph`, the list already shows the names the document gets. Without it, `users.user.GetUserByUserPrincipalName` came out cut as `users.user.G_26311f`.

## Write the server's document


{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps import --openapi openapi.yaml --tag users.user --method GET --name msgraph -o msgraph.yaml
```
{{< /command >}}

```text
wrote msgraph.yaml (server "msgraph", 4 tools, 0 operations left out). Review it, then hand it in with strazactl drafts create -f msgraph.yaml.
```

## Review it and set the credential


Open `msgraph.yaml` and read each tool. Delete each tool no role needs, here all but `users.user.ListUser` and `users.user.GetUser`. A tool you delete does not exist in Straza.

Graph's file declares no security scheme, so the import wrote `kind: none` and a comment at the top that says so. Delete the comment and replace the `credential` block at the end. In this block, `TENANT_ID` stands for your tenant id and `CLIENT_ID` for your application's client id:

```yaml
  credential:
    kind: service_token
    serviceToken:
      grant: secret
      tokenUrl: https://login.microsoftonline.com/TENANT_ID/oauth2/v2.0/token
      clientId: CLIENT_ID
      scopes: [https://graph.microsoft.com/.default]
```

Straza gets a short-lived token at `tokenUrl` with the stored client secret and sends it to Graph.

## Hand in the draft


{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl drafts create -f msgraph.yaml
```
{{< /command >}}

In this output too, `TENANT_ID` stands for your tenant id:

```text
Created draft 451 with 1 document. Nothing changes until a person publishes it.
  +   App/msgraph
  widens    App/msgraph Straza will send msgraph's own token to graph.microsoft.com, a host msgraph has not used before.
            after:  service_token graph.microsoft.com
            Type graph.microsoft.com to confirm it when you publish the draft in the console under Drafts.
  widens    App/msgraph Straza will send msgraph's secret to login.microsoftonline.com, the token address, a host msgraph has not used before.
            after:  secret login.microsoftonline.com
            Type login.microsoftonline.com to confirm it when you publish the draft in the console under Drafts.
  widens    App/msgraph msgraph will be reached at graph.microsoft.com, a host no server uses today.
            after:  graph.microsoft.com/v1.0
  widens    App/msgraph The token address of msgraph is at login.microsoftonline.com, a host no server uses today.
            after:  login.microsoftonline.com/TENANT_ID/oauth2/v2.0/token
  warning   App/msgraph msgraph has no secret yet. Every call fails until one is stored. After publishing, run strazactl apps secret set msgraph.
Publish draft 451 in the console under Drafts: http://localhost:8420/console/drafts/451
```

## Publish it


strazactl cannot publish, because an admin API token is not a person. Sign in to the console as a holder of `straza-global-mcp-admin`:

{{< clicks "Drafts" "Waiting" >}}

Open the draft that adds `msgraph` and press **Publish…**. The dialog lists the two new addresses:

| New address | What goes there |
|---|---|
| `graph.microsoft.com` | `Calls, with the server's token` |
| `login.microsoftonline.com` | `Gets the token, with the client secret` |

Type each address into the field beside it. Under **Sign-in**, paste the client secret into **Client secret**, or press **Add it later** and store it in the next step. After **Publish** the server is live, but nobody can call its tools until a role lists them.

## Store the client secret


{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps secret set msgraph
```
{{< /command >}}

At the prompt `Secret for the MCP server msgraph (input hidden):`, paste the client secret's value:

```text
secret set for the MCP server msgraph: the server's own secret, fingerprint 0cdb
```

In a script, set `STRAZA_SECRET_VALUE` instead.

## Create the role and assign it


Create a role on the server with the two tools, and assign it to the agent:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl roles create msgraph-readers --app msgraph --tools users.user.ListUser,users.user.GetUser --description "Reads users in Microsoft Graph"
strazactl assign msgraph-readers --user lab-straza-born-agent
```
{{< /command >}}

```text
created role msgraph-readers (01a274ef-ae8f-7bd4-8038-ba394ac219e7) on the server msgraph
assigned msgraph-readers to lab-straza-born-agent
```

A policy set can still deny a call or hold it for approval, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}) shows.

## Make the agent's first call


The agent's tool list now holds both tools, with nothing installed on its machine. Make one call by hand. The import gives a parameter whose name starts with `$` a key that starts with `_`, so `_select`, `_orderby` and `_top` are Graph's `$select`, `$orderby` and `$top`:

{{< command terminal="Agent's machine" purpose="client" >}}
```sh
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"docs-example","version":"1"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"msgraph__users.user.ListUser","arguments":{"_select":["displayName"],"_orderby":["displayName"],"_top":3}}}'; sleep 5; } \
  | straza mcp --harness claude-code
```
{{< /command >}}

In the answer, Graph's link to the next page reads `…`, because it holds a user's id in encoded form:

```text
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-06-18","serverInfo":{"name":"straza","version":"v1.0.0-2272-g2d12653f"}}}
{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"{\"@odata.context\":\"https://graph.microsoft.com/v1.0/$metadata#users(displayName)\",\"@odata.nextLink\":\"…\",\"value\":[{\"displayName\":\"ada\"},{\"displayName\":\"Admin\"},{\"displayName\":\"ben\"}]}"}]}}
```

## Read the records


{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl audit tail --app msgraph --type straza.audit.mcp --limit 2
```
{{< /command >}}

```text
#233012 [lab-straza-born-agent] {"data":{"app":"msgraph","arguments":"{\"_select\":[\"displayName\"],\"_orderby\":[\"displayName\"],\"_top\":3}","bindingId":"01a274ef-ae90-7645-be0c-fe0c0e92ce8d","credentialId":"01a274ef-a294-7d9e-add6-85ee08aadecf","credentialSource":"shared","default":true,"effect":"allow","event":"tool.pre","granted":true,"harness":"claude-code","reason":"allowed by role access. No policy rule gates this tool.","role":"msgraph-readers","ruleId":"","session":"01a274f0-1c9f-7257-b15f-4a18ffda4e46","setName":"","snapshot":"ef0c9d96c4f7cd9a58e6747d9a677016b7bd87ea935293c76ce657b5e13a1d87","tool":"mcp.call","toolName":"users.user.ListUser","user":"01a1bf4d-0fab-7288-a4a3-ab60080d910e"},"id":"725f0c71-8f9d-4017-939f-9a9bf0be6b05","source":"strazad","specversion":"1.0","time":"2026-12-14T14:29:01.834122838Z","type":"straza.audit.mcp"}
#233013 [lab-straza-born-agent] {"data":{"app":"msgraph","bindingId":"01a274ef-ae90-7645-be0c-fe0c0e92ce8d","call":"725f0c71-8f9d-4017-939f-9a9bf0be6b05","durationMs":142,"event":"tool.post","harness":"claude-code","httpStatus":200,"outcome":"ok","role":"msgraph-readers","ruleId":"","session":"01a274f0-1c9f-7257-b15f-4a18ffda4e46","setName":"","snapshot":"ef0c9d96c4f7cd9a58e6747d9a677016b7bd87ea935293c76ce657b5e13a1d87","tool":"mcp.call","toolName":"users.user.ListUser","user":"01a1bf4d-0fab-7288-a4a3-ab60080d910e"},"id":"ab49be69-c8c1-4e7c-b00f-b629cccf7cf5","source":"strazad","specversion":"1.0","time":"2026-12-14T14:29:01.976595546Z","type":"straza.audit.mcp"}
```

The allow record names the role `msgraph-readers` and, in `credentialId`, the stored secret the call carried. The outcome record holds `outcome` `ok` and `httpStatus` 200. Graph saw one request from your app, and Straza's records say which agent made it.

## Credential types {.nostep}


A REST API server takes the credential types `none`, `static`, `token` and `oauth`, as [Credentials]({{< relref "guides/serve-mcp-apps/credentials.md" >}}) and [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}) explain. Only a REST API server takes the server's own token, `service_token`, because Straza makes the call that carries the token. The wizard calls it **Server's own token**, with a client secret, a private key or [a token Straza signs itself](#a-token-straza-signs-itself).

{{< details summary="A token for one person, or for another audience" >}}

With `grant: assertion`, Straza signs a request with the stored private key and gets the token for it at `tokenUrl`. When the identity provider asks for them, add these to the `serviceToken` block:

| Key | What it is |
|---|---|
| `subject` | The person or account the token acts for. Google calls this domain-wide delegation. |
| `audience` | What the signed request names as its audience. Set it when the identity provider expects something other than the token address. |

The console's form has no field for either, so write them in the document.

Whoever publishes a new server with a `subject` ticks `The token of drive will act for kim@example.com.` When you change the subject of a live server, the line is `Straza will ask for the token of drive with another subject.` The draft's **Checks** name the subject.
{{< /details >}}

{{< details summary="What the import writes" >}}
The import writes the credential from the file's security schemes:

| In the file | In the document |
|---|---|
| One `http` bearer or basic scheme | `static` on the header `Authorization` |
| One `apiKey` scheme in a header | `static` on that header |
| One `oauth2` scheme with client credentials or an authorization code | `none`, and a note to set `service_token` or `oauth` |
| Anything else | `none`, and a note that says why |
{{< /details >}}

## A token Straza signs itself {.nostep}


App Store Connect has no token address. A caller sends a short-lived token with each request, signed with a private key. With `grant: self_signed`, Straza signs that token, and no agent sees the key. This block is for an individual key:

```yaml
  credential:
    kind: service_token
    serviceToken:
      grant: self_signed
      keyId: ABC123DEFG
      subject: user
      audience: appstoreconnect-v1
```


After you publish the server, store the key file:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
STRAZA_SECRET_VALUE="$(cat AuthKey_ABC123DEFG.p8)" strazactl apps secret set app-store-connect
```
{{< /command >}}

{{< details summary="Individual key or team key" >}}

| Key | Access | In the document |
|---|---|---|
| Individual key | What the user it belongs to can reach. If that user is limited to one app, so is the key. | `subject: user` and no `issuer` |
| Team key | Every app of the team | Your issuer id, such as `issuer: 00000000-0000-0000-0000-000000000000`, and no `subject` |

An individual key cannot use the provisioning endpoints or read sales and finance reports. Apple gives you a key's `.p8` file only once.
{{< /details >}}

{{< details summary="The keys of the block" >}}

In the console, pick **Server's own token** and then, in the row **Proves itself with**, **A token Straza signs**. The rows under it take the private key and every key of this table except `claims`.

| Key | What it is | App Store Connect |
|---|---|---|
| `keyId` | The id the API shows beside the key | The key id |
| `issuer` | Who signs | The issuer id for a team key. Leave it out for an individual key. |
| `subject` | Whom the token acts for | `user` for an individual key. Leave it out for a team key. |
| `audience` | Which API the token is for | `appstoreconnect-v1` |
| `claims` | Up to 8 more fixed values | None |

Straza needs `issuer` or `subject` and takes the rest as optional. App Store Connect also wants the key id and the audience. Leave out `tokenUrl`, `clientId` and `scopes` with this grant.

Apple's App Store Server API expects the app's bundle id as one more value, so its block also holds `claims: {bid: com.example.notes}`. Write `claims` in the document, because the console's form has no field for them.
{{< /details >}}

{{< details summary="The key and the token" >}}

Straza signs with `RS256` when the key is an RSA key of 2048 bits or more, and with `ES256` when it is a P-256 key such as Apple's `.p8` file. It refuses any other key when you store it. You can also paste the key on the server's page in the console.

To replace the key, publish the new key id and store its key file right after. Between the two steps the API refuses every call.

Straza dates each token one minute back, and the token expires eight minutes after Straza signs it. It signs a new one before then, and also after the API answers 401. You cannot change these times in the document. Apple accepts a token that lasts at most 20 minutes.

The document names one key id, so a role cannot have its own key. Two keys need two servers.

When you publish the draft, the dialog asks you to tick `Straza will sign its own tokens for app-store-connect with the stored private key and send them to api.appstoreconnect.apple.com, which it does not do today.` When you change the key id of a live server, it asks you to tick `Straza will sign the tokens of app-store-connect with another key ID.`
{{< /details >}}

{{< details summary="Older strazad replicas" >}}

Upgrade every strazad replica before you publish the first document with `grant: self_signed`. On a strazad that does not know this grant, every call of the server fails.

Do the same before you add `subject` or `audience` to a server with `grant: assertion`. An older strazad ignores both, so its calls act for the service account itself.
{{< /details >}}

## What decides a call {.nostep}


Once roles and policy sets allow a call, Straza checks its arguments against the tool and sends nothing when they do not fit. It sends one request, to the base address or to an upload address. A tool not marked `read` is sent at most once, so a write never runs twice.

| API answer | Agent's result |
|---|---|
| 2xx | The answer, when it is text, also UTF-16 with a byte order mark |
| 3xx | A failure that says Straza follows no redirect |
| 401 to the credential, or 429 | A failure in Straza's words: who renews the credential, or how long to wait |
| Another status | A failure with the API's text |
| Over 1 MiB, or the document's `maxResponseBytes` | A failure, and none of the answer |

Only root, `straza-global-mcp-admin` or `apps:write` adds a REST API server or changes its address, tools or token settings, because the credential goes to that address.

## What you see afterwards {.nostep}


The **Audit** page shows how each call ended, with a pill such as `HTTP 200`. A call whose arguments did not fit has an outcome record with `tool_error` and no `httpStatus`. When it needed approval, or Straza refused its file or upload address, it has a deny record instead. The log on the server's **Activity** tab holds only state changes and token failures. Repeated failures appear once.

## Next {.nostep}

[Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}) gives a role a server's tools and previews what its sessions see.
