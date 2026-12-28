---
title: Credentials
description: Store one shared secret for an MCP server, so the gateway adds it to every call and no agent ever sees it.
summary: >-
  A server that declares a `static` credential takes one shared secret, which Straza seals with
  its key-encryption key. The gateway adds it to every upstream call, so no agent ever sees it,
  and a role can carry its own override. Every view names a stored secret by its fingerprint,
  never by its value.
pagetype: how-to
weight: 20
draft: false
tested:
  version: v1.1.0-117-g106081a8
  platform: A throwaway standalone server in an Alpine container on Linux, beside the demo stack's MCP reference server, with strazactl on an admin API token minted in the console and the gateway call made through straza mcp from alice's enrolled machine in a second container. Every CLI step ran. The console steps were read from the console's source and not clicked
  except: the console steps, read from the console's source
  date: 2026-10-06
applies_to: both
keywords: credential secret injection upstream fingerprint
who: Admin
where: Console or strazactl, and the agent's machine
steps: true
modes: [console, cli]
mode_default: console
---


The gateway adds the credential a server declares to each upstream call. A static credential is the server's shared secret, or the override of the caller's role. When no credential can be found for a call that needs one, the call fails before it reaches the upstream. Every view identifies a stored secret by its scope and fingerprint, never by its value.


The server's manifest declares whose credential the upstream sees. This page covers the shared secret, `static`:

| The upstream needs | Credential kind | Who completes the next step |
|---|---|---|
| No credential | `none` | You register the server. |
| One shared secret for its calls | `static` | You declare the injection and store the server's secret or a role's override. |
| A token belonging to each person | `token` | You declare the server, and each person pastes their token on their self-service page or runs `straza connect <server>`. |
| A browser sign-in belonging to each person | `oauth` | You configure the provider and declare the server, and each person signs in from their self-service page. |

`none` is the default. [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}) covers `token` and `oauth`, and what agents run on there, because an agent cannot finish a browser sign-in.

## Before you start {.nostep}


- An installed server that declares `static`, such as the `scout-tools` server from [Add a server]({{< relref "guides/serve-mcp-apps/add-a-server.md" >}}).
- A login of the server's own admin, of `straza-global-mcp-admin`, or of an admin whose areas include MCP servers.

## Declare the credential


{{< console >}}
In the Add MCP server wizard, pick **One shared secret** on the Credential step and type the secret there. For a server that already runs, change the credential on its page:

{{< clicks "MCP servers" "scout-tools" "Overview" "Change" >}}

Press the **Change** of the Server authentication card. The sheet saves through a draft, like every change to a server.
{{< /console >}}


{{< cli >}}
The `credential` block says what kind of secret the server needs and how the gateway renders it. This is the block of the `scout-tools` manifest from Add a server:

```yaml
straza:
  runtime:
    kind: remote
    remote:
      url: http://demo-tools:3001/mcp
  credential:
    kind: static
    inject:
      as: header
      name: X-Demo-Key
      template: "{{secret}}"
```

Installing the manifest says what is missing and what to run:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps install -f scout-tools.yaml
```
{{< /command >}}

{{< see >}}`installed scout-tools (remote runtime). Health: degraded, requires a credential and none is stored. Set one with strazactl apps secret set scout-tools, which asks for the value at a hidden prompt.`{{< /see >}}
{{< /cli >}}


`inject.as: header` is valid only for the `remote` and `rest` runtimes, and `inject.as: env` only for `command` and `oci`, because a stdio process has no headers, a remote server gets no process environment, and for a REST API server Straza makes the request itself and starts no process. A REST API server runs with the kind `none`, `static`, each caller's own `oauth` or `token`, or `service_token`, and each kind that sends a value takes `inject.as: header`, except `service_token`, whose token Straza gets at the token address of the manifest or [signs itself]({{< relref "guides/serve-mcp-apps/rest-api-server.md#a-token-straza-signs-itself" >}}). `template` must contain `{{secret}}`, and the rendered value exists only on the gateway side. The parser refuses a `credential.inject` block with `kind: none` with `credential.inject is forbidden with kind none`. It refuses a static kind without one with a message that names the field, says why, and says what to set. For example, a header inject on a command runtime is refused with "credential.inject.as header needs a remote or rest runtime, because a command or oci runtime starts a process that reads an environment variable and gets no request headers. Use as: env with the variable name the process reads, for example API_TOKEN". The gateway never dials a server that takes a shared secret until that secret is stored, so a freshly installed one lists no tools until then. A REST API server lists the tools of its manifest from the start, and Straza refuses each call until the secret is stored.


A `command` server starts with `PATH`, `HOME` and `LANG` from strazad, the manifest's `env` entries and the injected credential, and nothing else from strazad's environment. An `oci` container gets only the `env` entries and the credential from Straza. Secrets strazad reads from its own environment, the store DSN and the metrics token among them, never reach the child. When the server needs a proxy or a certificate variable, put it in the manifest's `env`. For `oci`, the docker command line gets `PATH`, `HOME`, `LANG` and every `DOCKER_` variable, so a rootless or remote daemon keeps working, and the container never sees them. Because both kinds of server hold their static secret in their environment, give no role a tool that prints the environment, such as `get-env`.

## Set the secret


{{< console >}}
{{< clicks "MCP servers" "scout-tools" "Overview" "Set one" >}}

**Set one** sits on the secret's row of the Server authentication card, beside the chip `not stored`. The row has the name the wizard gave the secret: Secret, Secret for agents, Client secret or Private key. Type the secret and press **Store it**. The value is stored at once and never rides a draft. Once a secret is stored, the same row offers **Set it again**, which rotates it.

{{< shot name="server-secret-set" caption="The box that opens in the secret's row, with the pill `stored encrypted`, where you type the secret and press **Store it**. This server already has a secret, so the row reads **Set it again**." >}}

A role's override goes in the table Per-role secrets. **Add for a role** appears at the top of the table once a role holds [access on the server]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}). Press it, pick the role under `Pick an application role`, type its secret and press **Store it**.
{{< /console >}}


{{< cli >}}
Without `--role`, the command sets the server's shared secret. Run in a terminal, it asks for the value at a hidden prompt, so the secret never lands in a command line that shell history keeps.

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps secret set scout-tools
```
{{< /command >}}

```text
Secret for the MCP server scout-tools (input hidden):
secret set for the MCP server scout-tools: the server's own secret, fingerprint 19c6
```

A script fills `STRAZA_SECRET_VALUE` from its secret manager instead, and the command then reads it without a prompt. `--value` also works, but it puts the secret in the process arguments and the shell history.

The server turns `running` within seconds:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps list
```
{{< /command >}}

```table
NAME         VERSION  RUNTIME  STATUS   REASON  SOURCE  TOOLS  REACHED BY  CHECKED
scout-tools  0        remote   running  -       api     3      -           4s ago
```

The listing is trimmed to the one server. Setting the secret again with the same command rotates it. A role's override is the same command with `--role`, and the role must exist first, as [Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}) creates it:

{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps secret set scout-tools --role scout-tools-readers
```
{{< /command >}}

```text
Secret for the MCP server scout-tools, role scout-tools-readers (input hidden):
secret set for the MCP server scout-tools, role scout-tools-readers, fingerprint f0b5
```
{{< /cli >}}


The server seals the value with its key-encryption key, stored under the data directory unless `secrets.kekFile` names another path, and keeps only the ciphertext. It answers with a fingerprint, the first four hex characters of the value's SHA-256, so you can tell which value is stored without ever reading it. Straza then probes a remote server again under the new credential, and a rotation closes the pooled upstream sessions opened under the old value. A `command` or `oci` server runs every call on one secret, which it gets when its process starts, so Straza starts it again when that secret changes.


{{< fails >}}
`the MCP server demo-tools declares no credential (credential.kind none), so a secret would never be used. Change the manifest's credential block first.`
: Declare a credential in the manifest, then store the secret.
{{< /fails >}}

An override for a business role is refused with a sentence that ends in `Set the secret for an application role instead, or for the server itself.`, because a business role reaches tools only through the application roles it composes. An override for an approver role or a Straza role is refused with a sentence that ends in `cannot hold a secret`. Straza also refuses an override for an application role that holds no access on the server, with a sentence that ends in `Store it for a role of scout-tools.`, because no call there would read it.

## Read what is stored


{{< console >}}
{{< clicks "MCP servers" "scout-tools" "Overview" >}}

{{< shot name="server-overview" caption="The **Server authentication** card, with the type, how the secret is sent, and the secret's row with the chip `stored`, the time it was set and its fingerprint." >}}

The Server authentication card shows the type and how the secret is sent. The secret's row shows the chip `stored`, the time the secret was set and its fingerprint. Below its rows, the table Per-role secrets has one line per role, with the columns Role, Fingerprint and State. On a server that pins its objects, the row Listing credential reads `Stored` once one is stored. No row shows a value.
{{< /console >}}


{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps show scout-tools
```
{{< /command >}}

```text
SECRETS
SCOPE  ROLE                 KIND    FINGERPRINT  SET
app    -                    static  19c6         2026-10-06T21:08:38Z
role   scout-tools-readers  static  f0b5         2026-10-06T21:09:02Z
```

The output is trimmed to the secrets table.
{{< /cli >}}

No endpoint reads a secret back. The value goes in once, and Straza decrypts it only in memory, to use it or to compute its fingerprint.

## Prove the agent never sees it


{{< only form="cli" >}}This check runs on the agent's enrolled machine, where the console has no part.{{< /only >}}

Drive a governed call through the gateway from a machine enrolled as a holder of the role. The proxy carries the session token, and the gateway resolves the secret in memory, renders the header, calls the server and returns the result:

{{< command terminal="Agent's machine" purpose="client" >}}
```sh
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"docs-example","version":"1"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"scout-tools__echo","arguments":{"message":"hello through the gateway"}}}'; sleep 5; } \
  | straza mcp --harness claude-code
```
{{< /command >}}

```text
{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"Echo: hello through the gateway"}]}}
```

A `sleep` holds the pipe open while the replies come back, because the proxy stops when its input ends. The initialize reply is trimmed from the output. Nothing beyond the echo reached the agent, and the audit record of the call names the credential row that was used, by id, never by value. On your side, the server record the API returns carries health, tool names and the roles that reach it, and no field that holds a stored secret.

## Give a role its own secret {#role-secret .nostep}


An application role can hold its own stored secret for a server. This page calls it the role's override. A call that the role lets through then goes out with the override instead of the server's own secret. Use it when the API issues keys with different rights and your roles should match them. For example, you store a read-only key for `scout-tools-readers` and a key that may write for `scout-tools-publishers`.


What an override does depends on the server's runtime and its credential kind:

| Server | Override |
|---|---|
| `remote` or `rest`, kind `static` | Each call the role lets through carries it in place of the server's secret. |
| `rest`, kind `service_token` with a token address | It is a client secret or a private key of the server's one client, and Straza gets the token for that role's calls with it. |
| `rest`, kind `service_token` with `grant: self_signed` | Straza refuses to store one, because the manifest names one key id. |
| `remote` or `rest`, kind `oauth` or `token` with `agents: shared` | An agent with no token or sign-in of its own runs on it. A person's call never does. |
| `command` or `oci`, kind `static` | It changes no single call. The process starts with one secret, the server's own or else the override of the role whose name sorts first, and every call runs on it. |
| Kind `none`, or `oauth` or `token` with another `agents` value | Straza refuses to store one. |


You change nothing in the MCP server or the API. The server's manifest declares its credential as it does for a shared secret and names no role and no secret. An override belongs to one server and one role. On a `remote` server Straza opens a separate upstream session for each stored secret.


Store an override with the steps in [Set the secret](#set-the-secret): press **Add for a role**, or run `strazactl apps secret set scout-tools --role scout-tools-publishers`. Storing one writes an `apps.secret.set` record with the role and the scope, and removing one writes an `apps.secret.remove` record with the role.


On `remote` and `rest`, a call goes out with the override of the role whose access row let it through. When that role has none, the call goes out with the server's own secret, and it never takes another role's override. Say kim holds `scout-tools-readers` and `scout-tools-publishers`. Calls to the tools of `scout-tools-readers` run on the read-only key, and calls to the tools of `scout-tools-publishers` run on the key that may write. When neither an override nor the server's secret exists, the call is refused, as [When a session has no secret](#when-a-session-has-no-secret) shows. A secret that you stored for another credential type is not used either, as [Switch the credential type](#switch-credential-type) shows.

When two of a person's roles reach the same tool, the call belongs to the role whose name sorts first and carries that role's override. On a server that pins its objects, it belongs to the first role by name whose covers line covers the call. If both of kim's roles list the same tool, calls to it go out as `scout-tools-publishers`, with the key that may write. Keep the tools of roles with different overrides apart, so that each tool sits in one role.


The allow record of each call says which secret it went out with:

| Field | Content |
|---|---|
| `role`, `bindingId` | The access row that let the call through. |
| `credentialId` | The stored secret the call carried. |
| `credentialSource` | `shared`, for an override and for the server's own secret alike. |

Read the record on the **Audit** page, where the two ids stand under "The record as stored", or with `strazactl audit tail --app scout-tools --type straza.audit.mcp`. To tell an override from the server's secret, match `credentialId` against the list that `GET /v1/admin/apps/{id}/secrets` answers, where `{id}` is the server's name or its id. The Server authentication card and `strazactl apps show` give each fingerprint and no id. On `command` and `oci` the record names the secret the process started with, whatever role let the call through.


What Straza does not do:

- It does not check what an override can do at the API. A role reaches only the tools its access row lists, and the key decides what those tools may do. If you store a key that may write for `scout-tools-readers`, a tool of that role that writes succeeds, and nothing warns you.
- On a `service_token` server with a token address the manifest names one `clientId`, so every override is a client secret or a private key of that one client. Two sets of rights at the provider need two servers.
- With `grant: self_signed` the manifest names one key id, so the server takes one key and no override. Its page shows `one key for the whole server` in place of **Add for a role**. Straza does not use a role's earlier override. Two keys need two servers.
- On `command` and `oci`, an override does not separate the calls of your roles. When you need two keys with different rights there, publish two servers from the same command or image, each with its own secret and its own role. The enterprise profile does not run `command` servers.
- **Add for a role** offers the roles that hold access on the server, and Straza refuses to store an override for any other role. On a remote or REST API server, an override stored earlier for a role without access there is read by no call. The table Per-role secrets marks it with the chip `no access`, and the help icon beside the chip says to remove it.

## Switch the credential type {#switch-credential-type .nostep}


A server's or a role's stored secret works only for the credential type you stored it for. Say `scout-tools` is a REST API server with the kind `service_token`. Its stored secret is a client secret or a private key, and Straza uses it only to get or to sign the server's token. When you switch `scout-tools` to `static`, or to `oauth` or `token` with `agents: shared`, Straza does not send that value to the API. The same holds the other way round. When you stored a secret to be sent as it is, Straza neither uses it at a token address nor signs a token with it. After you publish the switch, store the secret again for the new type, as [Set the secret](#set-the-secret) shows.

Until you store it again, you see this:

- The draft that switches the type to `static` or `service_token` carries the warning `scout-tools's stored secret was saved for the other credential type. Every call fails until it is stored again.` On `oauth` or `token` with `agents: shared` it reads `scout-tools's shared secret was saved for the other credential type. An agent that falls back to it is refused until it is stored again.` Its fix reads `After publishing, run strazactl apps secret set scout-tools.`
- On `static` or `service_token`, the secret's row on the Server authentication card shows the chips `other type` and `calls refused`, and the help icon beside them says `Saved for another credential type. Calls are refused until it is stored again.` On `oauth` or `token` with `agents: shared`, it shows `other type` and `agents refused`, and the help says `Saved for another credential type. Agents that fall back to it are refused until it is stored again.` On a remote or REST API server, a role's override in that state carries the chip `other type` in the table Per-role secrets.
- A REST API server whose own stored secret is in that state shows `degraded` in the MCP servers list. Diagnostics on its page gives the reason and the command that stores the secret again.
- On `static` or `service_token`, each call is refused with a sentence that names the fix. On `static` the agent reads "Straza: the call was not sent to the MCP server scout-tools: MCP server scout-tools sends a stored secret, and the one stored for the server was saved for the server's own token, so Straza does not send it. An administrator stores it again with strazactl apps secret set scout-tools, which asks for the value at a hidden prompt."
- On `oauth` or `token` with `agents: shared`, the calls of a caller with a token or sign-in of their own still go through. Only an agent that falls back to the shared secret is refused. The sentence it reads opens with what the agent lacks, such as `agent build-bot has no token for app scout-tools`, and then names the fix.

On a remote or REST API server, while a role's override is in that state, the calls that would carry it are refused. They do not go out with the server's own secret, so store the override again with `--role` or remove it.


A switch can also bring an old secret back into use. Say `scout-tools` has the kind `none` and still holds a secret from before. The draft that switches it to `static` then says `Straza will send scout-tools's stored secret to tools.example.com in a header, which it does not send there today.`, and you type the host to confirm it when you publish. Each role's override gets its own sentence. On a `command` server the sentence is `Straza will give scout-tools's stored secret to the program it starts, which does not get it today.`, and you type the server's name. While [a second person]({{< relref "guides/changes/who-may-draft.md#require-a-second-person" >}}) is required, whoever wrote that draft cannot publish it. Remove a secret the server no longer needs with `strazactl apps secret remove scout-tools`, and no later draft can bring it back.

## When a session has no secret {.nostep}


Straza takes the override of the role whose access row allowed the call, and on a server that pins its objects that is the first role by name whose covers line covers it. When that role has none, Straza takes the server's own secret, and never another role's override. A server with `grant: self_signed` signs for every call with its own key. A `command` or `oci` server runs every call on one secret, its own or else the first override by name. When neither exists the call fails closed, the upstream is never contacted, and the agent reads "Straza: the call was not sent to the MCP server scout-tools: app scout-tools requires a credential, and none is stored for the server or for the role scout-tools-readers, which lets you call this tool. An administrator sets one with strazactl apps secret set scout-tools, which asks for the value at a hidden prompt, or adds --role scout-tools-readers to set it for that role alone." A remote server that never had a secret has not given Straza its tools yet, and a `command` or `oci` server without one does not run, so there the agent reads "Straza: the MCP server scout-tools has no stored secret yet, so its tools cannot be used. Ask an administrator to store it in the console under MCP servers, then try again. This call did not run." When a rule holds the tool for approval, Straza looks for the secret first, so nobody is asked and no approval is used. On a `service_token` server with a token address it asks there only after the approval, so a client secret that the provider refuses ends the call with the approval used. The health probe takes the server's own secret, so a server with only per-role rows is probed under the row of the role whose name sorts first.


On a server that pins its objects, a tool whose pinned reach is `credential` names no object in its calls and leaves the limit to the secret the call carries. Straza does not yet check what a role's own secret reaches, so such a tool goes only in a role on every object. The draft refuses it in a role on some, with a sentence that ends `Straza does not check a role's own login yet. Make a role on every repo for it.`, where your server's own type stands in place of repo. A call to such a tool is therefore granted by a role on every object, and its secret follows the order above. ghapp marks no tool this way, because every ghapp tool but `repo_list` names its repository, and `repo_list` is marked `all`.

## The listing credential {#listing-credential .nostep}


A server that pins its objects, as [Limit a role to some objects]({{< relref "guides/serve-mcp-apps/limit-a-role-to-some-objects.md" >}}) pins ghapp's repositories, holds a third kind of stored secret beside its own and the role overrides: the listing credential. Straza calls the server's listing tool itself, in the background, to keep the list of objects a role can pick from, and the listing credential is the token on that call. It is a second token for the server's MCP endpoint, which the server accepts for its listing tool only. It is neither a GitHub token nor a database password: ghapp keeps its GitHub App's key, and adaptive-pg-mcp keeps its own database logins. You make the value, put it in the server's config, and give Straza the same value. ghapp, set up without client credentials, reads it as `GHAPP_MCP_LISTING_TOKEN` beside its own secret `GHAPP_MCP_GATEWAY_SECRET`, and refuses to start while the two are the same.

Straza sends the listing credential on its listing call and on the other requests of the MCP session it opens for that call: the handshake, a ping every 20 seconds by default and the closing `DELETE`. No agent's call carries it, so the order above never reaches it, and the listing never falls back to the server's own secret or a role's. It is kept apart from the server's own secret because that secret travels on agents' calls, so a leaked listing credential can only list names. A server that takes no credential needs none, and neither does a server on the `command` or `oci` runtime: Straza lists such a server without one and refuses to store one for it.

{{< console >}}

{{< clicks "MCP servers" "ghapp" "Overview" "Set one" >}}

The Server authentication card has the row **Listing credential** under the secret's row. Before the pin it reads `Pin repos first.`, with your own server's plural, and after it `Not set.` with **Set one**. A value the server already runs with goes in the box after `or paste`, and **Store** sends it. **Generate** fills the box with a random value made in the browser, shown in clear with **Copy** and `Put this value in ghapp's config and restart ghapp, then press Store.` Store it only once the server runs with it, because storing starts a listing that fails until then. Once one is stored, the row reads `Stored` with **Set it again** and **Remove**, and with the fingerprint until you leave the page.
{{< /console >}}

{{< cli >}}

Store it once the pin is published, with the same command and `--listing`, which asks for the value at a hidden prompt too: `strazactl apps secret set ghapp --listing`. `strazactl apps secret remove ghapp --listing` removes it.
{{< /cli >}}


A server that pins nothing refuses it with `ghapp pins no object type, so a listing credential has no use. Pin its objects first with strazactl apps objects draft ghapp, then publish the draft.` The answer names the fingerprint and never the value, as for the other secrets. Each set and each removal writes its `apps.secret.set` or `apps.secret.remove` record with the scope `listing`. The SECRETS table of `strazactl apps show` lists the server's own secret and the role overrides only, and a missing listing credential shows on the server's Repos tab and in `strazactl apps objects ghapp` instead.

## Remove a secret {.nostep}


A secret is removed on its own, and the server stays installed. Removing the server's own secret leaves every role's override stored. Each removal is an audit record with the actor. When you delete a role, each secret stored for it is deleted with it, and each writes an `apps.secret.remove` record with the reason `role deleted`. With no secret left, a remote server reads `degraded` again, with the same reason as before the first set. Straza stops the process of a `command` or `oci` server, which then reads `pending` with the reason `waiting for a credential (strazactl apps secret set)`. A REST API server stays `running`, and each call is refused.

{{< console >}}
On the Server authentication card, press **Remove** on the row of the secret, then **Remove secret**. For a `service_token` server's own secret that button reads **Remove client secret** or **Remove private key**. The dialog says what changes first, such as `Calls by scout-tools-readers fall back to the shared secret.`
{{< /console >}}

{{< cli >}}
{{< command terminal="Terminal" purpose="administration" >}}
```sh
strazactl apps secret remove scout-tools --role scout-tools-readers
strazactl apps secret remove scout-tools
```
{{< /command >}}

```text
removed the secret for the MCP server scout-tools, role scout-tools-readers
removed the server's own secret for the MCP server scout-tools
```

Removing a row that is not there answers "no secret is stored for the MCP server scout-tools (role scout-tools-readers)".
{{< /cli >}}

## Keep secrets out of the manifest {.nostep}


Straza refuses a draft whose manifest holds a new value that its secret scan recognizes as a secret, and only warns about a long random-looking one. It stores each manifest it accepts in plain text, exactly as it was written. The database, every backup of it and a file in the apps directory therefore hold every environment value, argument and address of a manifest in clear, and the host's process list shows a command server's arguments. Straza shows these values masked, as `[REDACTED]`, `?…` and `#…`, on the admin API, in `strazactl apps export`, on the console, in a health reason and in the server log. That covers every environment value, every value and default in the server block, each argument or other value the secret scan reads as a secret, and the user part, the query, the fragment and a generated path part of every address. A value the scan does not flag still prints in the server log when the server itself writes it there. Keep a secret in a stored credential with `credential.inject`, which Straza keeps encrypted. Straza injects one secret per server, as a header or an environment entry.


The gateway never forwards the agent's own `Authorization` header upstream. That header carries the Straza session token, which has no business at the server, and the injected header wins even when a client sends one. A server that expects the client's own bearer therefore needs the `oauth` or the `token` kind, where the credential is the person's, as [Each caller's own credential]({{< relref "guides/serve-mcp-apps/caller-credentials.md" >}}) shows.

## Next {.nostep}

[Access per role]({{< relref "guides/serve-mcp-apps/catalogs-per-role.md" >}}) gives a role the server's tools.
