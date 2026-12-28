---
title: Ports and network
description: The listeners strazad opens, what each address on them serves, and every connection a deployment makes in each direction.
pagetype: reference
weight: 50
draft: false
keywords: ports network listeners firewall outbound telemetry usage data push relay
---


Use this page to write the firewall rules and ingress routes for a Straza deployment. strazad opens at most two listeners. Every other connection goes out, from strazad or from an agent's machine. An agent's machine accepts no connection from the network.

## Listeners


There is no separate metrics port and no debug port. The embedded event bus has no socket at all.

| | Main listener | Approver listener |
|---|---|---|
| Setting | `server.listen` | `server.approverTLS.listen` |
| Default address | `127.0.0.1:8420` in standalone, this machine only. `:8420` in enterprise, every interface. | `:8443` on every interface in standalone, created at the first start. Off in enterprise until you configure it. |
| What it serves | Every address in the next table, over HTTP | The `/v1/approver/` routes and `/readyz`. Every other address answers 404. |
| Who connects | straza clients, strazactl, browsers, your IGA tool, MCP clients, Prometheus, and Slack's button callback | The phone approval app and load balancer probes |
| TLS | Plain HTTP until you set `server.tls.certFile` and `server.tls.keyFile`. In enterprise, strazad logs a warning at every start while the listener is plain HTTP. | Always, TLS 1.2 or newer. The certificate is self-signed by default, and the phone pins it at enrollment. |


The approver listener allows 10 requests a second from each connecting address, set by `server.approverTLS.perIPRPS`. It takes the address from the connection and never from `X-Forwarded-For`. It counts an IPv6 client by its /64 network, so one host cannot get a new allowance per address.

[Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md#listener" >}}) shows the listener rows of both profiles side by side.

## What the main listener serves


| Address | What it is | Who uses it |
|---|---|---|
| `/v1/` | The JSON API of the [API reference]({{< relref "reference/api.md" >}}), the revocation stream at `/v1/push` and Slack's button callback at `/v1/approval/callbacks/slack` | strazactl, the straza client, the console, the self-service page, connectors and Slack |
| `/healthz`, `/readyz`, `/version` | Probes that answer without a token | Load balancers and monitoring |
| `/.well-known/straza/` | Discovery documents: the session token keys, the snapshot keys, where a client signs in, and the client assertion keys | straza clients, gateways and your identity provider |
| `/console/` | The console. The root address `/` redirects there. | Admins in a browser |
| `/self-service/` | The self-service page. Its former address `/approvals/` redirects there, permanently. | People in a browser |
| `/mcp` and `/mcp/` followed by a server's name | The MCP gateway. `/mcp` serves every server you may reach, and a server's own address serves its tools under their own names. | MCP clients and `straza mcp` |
| `/scim/v2/` | The SCIM 2.0 endpoint | Your IGA tool, with an admin API token that carries `scim:read` and `scim:write` |
| `/metrics` | The Prometheus metrics | Prometheus |
| `/oidc/` and `/.well-known/openid-configuration` | Straza's own sign-in | straza, the console and AI agents with a key of their own |


`/metrics` answers anyone who reaches the listener until you set `server.metricsToken`. Its counts carry labels for the MCP server, sink, route, status, effect, lane and door. No metric names a session or a user. [Metrics and alerts]({{< relref "guides/operate/metrics-and-alerts.md" >}}) sets the token and lists every metric.


In standalone, Straza's own sign-in covers every person and every AI agent that has a key of its own. People use the browser at `/oidc/authorize`, or a code at `/oidc/device`.

In enterprise, it covers only those AI agents and the break-glass admin. The agents use the client credentials grant, and the admin uses sign-in pages closed to every other account.

`/oidc/authorize` sends its answer for the console and the self-service page to `/console/signin` under `server.publicUrl`. Any other answer goes only to 127.0.0.1 or `[::1]`, the machine of the browser that signed in.

## The approver listener


The approver listener lets a phone reach a server whose main listener is plain HTTP inside a trusted network. A phone connects only over TLS, and only to the key it pinned at enrollment.

In standalone, strazad creates the key pair at the first start and guesses a public URL from the host's first LAN address. In enterprise, set `listen`, `certFile`, `keyFile` and `publicUrl` under `server.approverTLS` together, or set `server.approverTLS.autoMint: true`.

When an ingress with a publicly trusted certificate already serves the approver routes, set `server.approverPublicUrl` to its address instead. You then need no second listener. [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md" >}}) shows both shapes.


{{< fails >}}
`Set server.approverTLS.listen to a free port, or server.approverTLS.autoMint: false to run without the dedicated approver surface`
: Another process holds the approver port, so strazad does not start. The message starts with `approver listen` and the port. Free the port, move the listener to another one, or turn it off as the sentence says.
{{< /fails >}}

## What the two profiles bind, observed


The [demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}) runs the enterprise profile under Docker Compose. `up.sh` starts the base file alone, which publishes `8420` and `8443` on every interface. The stack recorded below adds the loopback override, `compose.loopback.yaml`, which binds both to `127.0.0.1` instead.

{{< command terminal="Docker host" purpose="the demo stack" >}}
```sh
docker ps --format '{{.Names}}\t{{.Ports}}' | grep strazad
```
{{< /command >}}

```text
straza-eval-strazad-1	127.0.0.1:8420->8420/tcp, 127.0.0.1:8443->8443/tcp
```

{{< see >}}Both ports are bound to `127.0.0.1`.{{< /see >}}


A standalone server with no configuration file binds the main listener to loopback and the approver listener to every interface. `netstat` shows this after the first start.

{{< command terminal="Inside the container" purpose="standalone, no configuration file" >}}
```sh
netstat -tln
```
{{< /command >}}

```text
Proto Recv-Q Send-Q Local Address           Foreign Address         State
tcp        0      0 127.0.0.1:8420          0.0.0.0:*               LISTEN
tcp        0      0 :::8443                 :::*                    LISTEN
```

{{< see >}}Port 8420 on `127.0.0.1` and port 8443 on every interface.{{< /see >}}

The start log names the same two listeners. strazad guessed the approver's public URL from the container's own address, so it works on that network and nowhere else.

{{< details summary="Recorded start log" >}}
```text
{"time":"2026-09-28T20:03:44.263721273Z","level":"INFO","msg":"approver surface serving","addr":"[::]:8443","publicUrl":"https://172.17.0.4:8443","pin":"sha256/fhsumsu3W/yi4vUhvo4l5RBud2S3GxLjvjbuH8C1v8g=","cert":"data/approver-tls/cert.pem","certExpires":"2028-12-26T20:03:43Z","autoMinted":true}
{"time":"2026-09-28T20:03:44.26376128Z","level":"INFO","msg":"strazad serving","addr":"127.0.0.1:8420","profile":"standalone","publicUrl":"http://127.0.0.1:8420","tls":false,"version":"v1.1.0"}
```
{{< /details >}}

## Outbound connections


strazad, straza, strazactl and the console send no usage data, and none of them checks for updates. The push relay at `https://push.straza.ai` is the only service operated by Straza that strazad connects to. Every other destination in the table below is a system you configure. A standalone server started with no configuration file opens no outbound connection at all.


The relay is off when strazad runs on its own. The Helm chart, the compose file at `deploy/compose/docker-compose.yaml` and the demo stack turn it on, so that the approver app on iOS and Android gets requests with no Apple or Firebase account on your side.

With the relay on, strazad registers with an empty request and gets an anonymous token. Then it sends one message per phone notification, with:

- the phone's platform and push route
- a delivery deadline
- the reference of the approval, or of a new device to confirm
- whether it waits for a decision or its status changed

The command, its arguments and every name stay in your deployment. The relay also sees the address each request comes from.

To turn the relay off, set one of these:

- `approval.push.relay.enabled: false`
- `pushRelay.enabled: false` in the chart
- `STRAZA_APPROVAL_PUSH_RELAY_ENABLED=false` for the compose file

[The hosted relay]({{< relref "guides/approve/push-and-connectivity.md#the-hosted-relay" >}}) explains how it works and its limits.


strazad connects to these systems.

| Destination | Setting | When strazad connects |
|---|---|---|
| Your identity provider | `oidc.issuer`, or `oidc.discoveryUrl` when strazad reaches the provider at another address | Once `oidc.issuer` is set, in either profile, to fetch the provider's discovery document and keys and to verify ID tokens. Standalone needs no provider, because it is its own issuer. |
| Microsoft Entra ID and Microsoft Graph | `identity.entra.tenant` and `identity.entra.clientId` | While `identity.entra` is on, at `login.microsoftonline.com` for an access token, then at `graph.microsoft.com` to write a security group for each role and to read its members, once a minute by default |
| Postgres | `store.dsn` | On every store operation while `store.driver` is `postgres`, the enterprise default. Standalone defaults to SQLite under `dataDir`. |
| NATS JetStream | `events.url` | In either profile, once `events.embedded` is `false` and `events.url` names the server. `STRAZA_EVENTS_URL` does both in one step. Otherwise the bus runs inside strazad with no socket. |
| Slack | `approval.channels.slack.*` | At `slack.com/api`, when an approval request or an admin's test message notifies Slack (`chat.postMessage`), when it is decided or expires (`chat.update`), and when someone presses a button (`users.info`). The press itself comes in on `/v1/approval/callbacks/slack`. |
| Firebase Cloud Messaging | `approval.push.fcm.*` | For each notification, at `fcm.googleapis.com`, with an access token from `oauth2.googleapis.com` |
| Apple Push Notification service | `approval.push.apns.*` | For each notification, at `api.push.apple.com`, or at the sandbox host when `environment` selects it |
| WebPush and UnifiedPush endpoints | `approval.push.allowedPushHosts` | For each notification, at the endpoint the phone or browser registered, only when its host is on the allowlist. An empty allowlist refuses every registration. |
| A push relay | `approval.push.relay.url`, by default `https://push.straza.ai` | For each phone notification while `approval.push.relay.enabled` is true |
| OAuth providers | `oauth.providers` and the `tokenUrl` of each, which the `github` provider fills in itself | To redeem a person's sign-in for a server, to refresh that token, and to get an AI agent's own token for a server whose manifest sets `credential.agents: client_credentials`. For an Entra agent blueprint that takes two requests to the tenant's token endpoint. |
| Webhook sinks | `sinks[].url` | One POST per event or per batch, from a queue that survives a restart, signed with HMAC when the sink sets `secret` or `secretFile` |
| `remote` MCP servers | The URL in the manifest's `runtime` block | To reach the server. If only a draft names it, strazad connects once, with no credential, when a person asks the draft to contact it. |
| Image registries of `oci` MCP servers | The manifest's `runtime` block | To pull the server's image. The server itself runs beside strazad, as a `command` server does. |
| `rest` MCP servers | The manifest's `baseUrl` | One HTTP request below that address for each tool call. strazad follows no redirect, and a draft sends no test request. |
| Upload addresses of a `rest` server | `request.address.hosts` of the tool | When a tool with `request.address` sends its file, over HTTPS on port 443, to an address on one of these hosts that the API handed out |
| Token address of an MCP server | The manifest's `credential.serviceToken.tokenUrl` | To get the server's own token when its credential kind is `service_token`. With `grant: self_signed` there is no token address. |
| An object store for transcripts | `capture.bodyStore.endpoint` | When transcript bodies are kept outside the database, in the enterprise profile |


strazad makes no connection to your IGA tool to sync identities. The IGA tool pushes users and role membership over SCIM to `/scim/v2/`, and a pull connector reads `/v1/admin/`. Both use an admin API token whose scope names its areas. An IGA tool behind its own firewall needs one route to strazad, and strazad needs none to it.


An agent's machine makes three kinds of outbound connection.

- `straza service`, the Straza background service, connects to strazad's main listener for enrollment, check-in, decisions, the audit upload and the revocation stream at `/v1/push`. That stream is server-sent events on the same address, so no client ever reaches the event bus. `straza doctor` also probes `/healthz` and `/version` itself and tries a TLS handshake with the approver address strazad advertises. `straza install --managed` fetches the managed wiring.
- In enterprise, the service also connects to your identity provider. For a person's machine it does so once, at enrollment, to redeem the browser sign-in or to run the sign-in with a code. For an AI agent whose client secret an administrator gave the service, it does so at enrollment, and at a session start when the agent's cached ID token has expired.
- When an agent runs git on a repository that a Straza server lists for git, the service also connects to that git server at the address in the manifest's `straza.git.url`, such as `https://ghapp.example.com`.

The service listens only on a local socket, or on a named pipe on Windows. The hooks and the other straza commands on the machine reach it there.

| Service | Socket or pipe |
|---|---|
| System service on Linux | `/run/straza-service/service.sock` |
| System service on macOS | `/opt/straza/run/service.sock` |
| Started with `STRAZA_HOME` set, on Linux or macOS | `$STRAZA_HOME/service.sock` |
| Windows service | `\\.\pipe\straza-service`, which refuses callers from other machines |


A browser sign-in opens one port for a few minutes. While `straza enroll` waits for a person's sign-in, the service listens on 127.0.0.1 only, for the one redirect the identity provider sends to `http://127.0.0.1:<port>/callback`. It closes the port when that answer arrives, or after 5 minutes.

The system picks a free port. If your identity provider accepts the redirect only with the exact port registered for Straza, set `oidc.loopbackPort` on strazad to that port, from 1024 to 65535. strazad publishes it to the clients in `/.well-known/straza/idp.json`. No other program on the machine may hold it while a sign-in waits.

## Compose and Helm


The Helm chart's Service exposes `service.port` 8420. The approver listener is off by default. When you turn it on, the chart publishes `approverTLS.port` 8443 on the Service.

The chart's Ingress renders one rule for the whole main listener, so put it on an internal ingress class, a VPN or an authenticating edge. To expose only some of the addresses, leave `ingress.enabled` off and write the routes with your provider's own objects.


Beside strazad, the demo stack publishes these ports, and none of them belongs to Straza.

| Service | Port |
|---|---|
| Keycloak | 8480 |
| midPoint | 8087 |
| The landing page | 8400 |
| Elasticsearch, with the SIEM file | 9200 |
| Kibana, with the SIEM file | 5601 |

The loopback override binds Keycloak, midPoint and the landing page to `127.0.0.1`. The SIEM file binds Elasticsearch and Kibana to `127.0.0.1` on its own.
