---
title: Hardening
description: Every security setting checked against its default in both profiles, and each control the profiles leave to you turned on, with the command that proves it.
summary: >-
  The enterprise profile starts strict: unmatched local tools are denied, a lost server denies
  at token expiry, the audit queue waits instead of dropping decision records, and a harness
  needs a managed install. A standalone server relaxes all four. Each security setting is listed with both
  defaults, and each control left to you comes with the command that proves it.
pagetype: how-to
weight: 13
draft: false
who: Admin
where: Terminal that reaches strazad, with strazactl on an admin API token, and the strazad config file
steps: true
tested:
  version: v1.1.0
  platform: on the enterprise demo stack and on a standalone server in a Linux container
  date: 2026-09-28
applies_to: both
keywords: hardening security settings defaults tls listen metrics token version response headers body cap rate limit approver pin attestation floor localToolDefault unsignedOwnDecisions secondPerson disableSSL admin api token scim rotation signing key sinks sandbox
---





You tighten a running Straza server one control at a time, and each change comes with the command that proves it. The enterprise profile already starts from a strict floor:

- Local tools are denied unless a policy allows them.
- When the server cannot be reached, everything is denied once the token expires.
- The audit queue waits rather than drops a decision record.
- Claude Code, Codex CLI and Gemini CLI get a session token only from a managed install whose reported hashes match the registry.

A standalone server relaxes all four for a single machine. The table below names the setting behind each of them, beside every other security setting and its default in both profiles. The numbered steps after it are the controls that neither profile can turn on for you, because each needs a fact only you hold: a certificate, a token, a role name, a receiver.

## Security settings and their defaults {.nostep}


This table covers who can reach strazad, what it shows without a token, what happens to a call that no rule decides, and what the audit trail keeps. A row marked Fixed has no setting that changes it. Three other pages hold the rest:

- [Standalone and enterprise compared]({{< relref "reference/standalone-and-enterprise.md" >}}) lists every other difference between the profiles.
- [Lifetimes and timeouts]({{< relref "reference/lifetimes-and-timeouts.md" >}}) says what happens when each lifetime runs out.
- [Configuration]({{< relref "reference/configuration.md" >}}) lists every key with its environment variable.

| Setting | What it controls | Standalone | Enterprise |
|---|---|---|---|
| `server.listen` | The address of the main listener, which serves the API, the console and the gateway | `127.0.0.1:8420`, this machine only | `:8420`, every interface |
| `server.tls.certFile` and `keyFile` | TLS 1.2 or newer on the main listener | Unset, so plain HTTP with no warning | Unset, so plain HTTP with a warning at every boot |
| `server.approverTLS.autoMint` | A second listener, HTTPS only, that serves only the phone approver routes | `true`: port 8443 on every interface, with a self-signed certificate it creates in the data directory | `false`: no approver listener until you configure one |
| `server.approverTLS.perIPRPS` | Requests per second from one connecting address to the approver listener. An IPv6 client counts by its /64 network | 10 | 10 |
| `server.loginPerIPRPS` | Requests per second from one client address to the password sign-in, and under enterprise to the agent token endpoint too. Starting a device code sign-in has a separate budget. An IPv6 client counts by its /64 network | 2 | 2 |
| `server.maxBodyBytes` | The largest request body, except on `/mcp`, which `server.mcpMaxBodyBytes` caps, and `/v1/audit/batch`, which caps its own at 4 MiB | 1 MiB | 1 MiB |
| `server.mcpMaxBodyBytes` | The largest body of one request to the MCP gateway, on `/mcp` and on each server's own endpoint, from 1 byte to 8 MiB. The files that a call sends do not count. | 4 MiB | 4 MiB |
| Fixed | The most JSON values in one request to the MCP gateway or in one decision request of a client, and the deepest such a request may nest its lists and objects | 100,000 values, 128 levels | 100,000 values, 128 levels |
| Fixed | The same two limits for one check-in, and the longest token it may carry | 1,000 values, 16 levels, 32 KiB | 1,000 values, 16 levels, 32 KiB |
| Fixed | The request line and headers of one request, on both listeners | 64 KiB | 64 KiB |
| `GOMEMLIMIT`, or the memory limit of strazad's container or service | The memory that all requests in flight on `POST /v1/decide` and on the MCP gateway, with the answers of their servers, may hold together | Half of Go's memory limit, 204 MiB under a 512 MiB limit or with no limit | The same, so 204 MiB under the chart's 512Mi |
| Fixed | How long an agent has to read an answer that added to its call's memory charge, before strazad closes the connection and frees the memory | 30 seconds plus one second for each 64 KiB of the answer as JSON prints it | 30 seconds plus one second for each 64 KiB of the answer as JSON prints it |
| Fixed | How long strazad keeps an HTTP/2 connection open when it has data to send and cannot write a byte | 30 seconds | 30 seconds |
| Fixed | The largest message of an answer from an MCP server: a JSON answer whole, one event of a streamed answer, or one line from a server that runs as a command or in a container | 16 MiB | 16 MiB |
| `server.metricsToken` | A bearer token that `/metrics` requires | Unset, so `/metrics` answers anyone who reaches the listener | Unset, the same |
| Fixed | Browser hardening headers on the answers of both listeners, with the two exceptions named below | Always sent | Always sent |
| Fixed | `/version`, `/healthz` and `/readyz` on the main listener | Answer without a token | Answer without a token |
| Fixed | The signed policy snapshot at `/v1/snapshot` | Answers without a token | Needs a checked-in session |
| `capture.bodyStore.disableSSL` | Turns off TLS to the S3-compatible store that holds recorded conversation bodies | Not used, because standalone keeps bodies in its database | `false`, so TLS stays on |
| `oidc.jitProvision` | Creates a user at their first verified sign-in | `true` | `false`, because your IGA tool creates users over SCIM |
| `governance.minAttestation` | The lowest attestation that a check-in gets a session for | `none`, any install | `managed`, a managed install whose files match the registered hashes |
| `governance.offlineGraceTTL` | How long `straza service` keeps deciding from its last signed policy after its token expires, while strazad cannot be reached | 15 minutes | 0, so it denies once the token expires |
| `governance.sessionMaxLifetime` | The longest a session lives from its start | 12 hours | 12 hours |
| `governance.signInMaxAge` | How long a person's key enrollment lasts, counted from their sign-in at the identity provider and never renewed by use | 7 days | 7 days |
| `governance.minCustody` | The lowest custody the client may report for a person's machine key: `account` for a key that `straza service` holds under its own OS account, `user` for a key in the person's own account | `user` | `account` |
| `governance.minSignIn` | The lowest sign-in that strazad must have recorded for a person's machine key: `browser` for a sign-in in a browser on the machine being enrolled, `code` for a sign-in code approved on any device | `code` | `browser` |
| `governance.localToolDefault` | The decision for a call that no rule matches and that is not an MCP tool call: a local tool, a tool Straza does not know, or a call that names no tool | `allow` | `deny` |
| Fixed | An MCP tool call that no role of the session has access to and no rule matches, such as a call to a server a person added to their own harness | Denied | Denied |
| Fixed | An MCP server that runs as a command | Runs as a child process of strazad, with its user, files and network | Refused, with no setting to allow it |
| `apps.allowLoopbackUpstreams` | Whether strazad dials a remote MCP server or a REST API at a loopback address. Link-local, cloud metadata and unspecified addresses are refused in both profiles | `true` | `false` |
| `approval.unsignedOwnDecisions` | Whether a person may decide their own request from the console or Slack, which carry no device signature | `false`, so only an enrolled phone or browser decides it | `false`, the same |
| `admin.secondPerson` | Whether a change that widens access needs a second person to publish it. A try without one is refused and leaves an audit record | `false` | `false` |
| `governance.auditBackpressure` | What strazad does with audit records that the database cannot take | `drop-with-counter`: decisions go on, and lost records are counted | `block`: records stay queued until the database takes them, and once 4,096 wait, a new decision waits up to 25 seconds and is then refused |
| `governance.sentinel.enabled` | The audit sentinel, which flags patterns after the fact and blocks nothing | `false` | `false` |

`governance.signInMaxAge` counts from the `auth_time` that the identity provider sends for the sign-in, or from the enrollment when it sends none. Whether that sign-in makes the person authenticate again is up to the identity provider's own session policy. If you lower this setting for an AAL2 policy, set the identity provider's reauthentication period to match.

strazad checks `governance.minCustody` and `governance.minSignIn` at enrollment, at every key check-in and at every refresh. The custody is what the client reports, and strazad cannot verify it.

With two exceptions, every answer of both listeners carries these headers, so no other site can frame the console's Approve button:

- `X-Content-Type-Options: nosniff`
- `X-Frame-Options: DENY`
- `Referrer-Policy: no-referrer`
- `Content-Security-Policy: frame-ancestors 'none'`

The exceptions are two answers of the approver listener: the 404 for a path it does not serve and the 429 for too many requests from one address. strazad sets no fuller content security policy, because the console uses inline styles and an enterprise sign-in loads your identity provider from another origin. If your own policy needs one, set it at your ingress and check that the console still signs in behind it.


The MCP gateway, on `/mcp` and on each server's own endpoint, answers 403 when the `Origin` header of a request names any address but Straza's own. A web page at another address therefore cannot call it from a browser. Straza's own address is the origin of `server.publicUrl`. When that is a loopback address, the loopback address the request came in on counts too, with the same scheme and port. MCP clients outside a browser send no `Origin` header, and a request without one passes. A refused request writes no audit record, because no caller is known yet.

`/version` answers anyone who reaches the main listener. It names the exact version and commit, the Go version, the operating system and architecture, the profile and the runtimes this host can start MCP servers with. When strazad serves the approver listener itself, it adds the approver's address, pin and certificate expiry, and the certificate's path when strazad minted it. `strazactl status`, `straza doctor` and the console's footer read it with no token.

`/readyz` answers ok or unavailable for each component, and strazad's log holds the cause. The approver listener serves only the approver routes and `/readyz`, so it answers `/version` and `/healthz` with 404.


`server.mcpMaxBodyBytes` bounds what one request to the gateway can make strazad hold. You cannot turn the cap off, because strazad refuses to start on 0 or any other value outside 1 byte to 8 MiB. The ceiling is 8 MiB because the straza client keeps at most 8 MiB of a request to send it again after a proof challenge.

strazad also limits how long a request may take to arrive:

| Part of the request | Time |
|---|---|
| The header | 5 seconds |
| The header and body together | 30 seconds |
| The body of a gateway request or an audit upload, once its session token is verified | 4 minutes |

The 4 minutes give 8 MiB the same pace that 30 seconds give 1 MiB. A request without a valid session keeps the 30 seconds. A client that stalls mid-body therefore holds its connection and buffer for at most these times. Event streams, streamed replies and approval waits read their body first, so they run on.

A small body can still be costly to read, because a megabyte of empty lists holds hundreds of thousands of values. strazad therefore counts the values and the nesting of a gateway request before it builds anything from it.

In these three cases strazad logs one warning line with the session's id, and the agent reads why:

| Cause | What the agent reads |
|---|---|
| The body is over the size limit | A sentence that names the setting |
| The body arrives too slowly | That Straza cut it off, and to check the network or send less |
| Over 100,000 values or 128 levels | A sentence that names the limit |


A request that carries the files of a call has limits of its own. The call itself, which comes in front of the files, stays under `server.mcpMaxBodyBytes` and the 4 minutes. The files have no limit on their total time, but strazad ends an upload when less than 1 MB arrives in a minute. [Send a file]({{< relref "guides/serve-mcp-apps/send-a-file.md#limits" >}}) lists the others.


Many requests that each stay inside these limits can still add up past the pod's memory. strazad therefore charges each request on the MCP gateway and on `POST /v1/decide` against a memory budget, from before it reads the body until it answers. The budget is half of Go's memory limit: 204 MiB under a 512 MiB limit. A request that does not fit is refused before anything is decided, and it writes no audit record. Its caller is told to retry.

| Request | Charge |
|---|---|
| An MCP request until it is decided | 24 times its body plus 350 bytes for each value in it, and more when an active policy set carries Rego |
| An MCP request while its tool runs | 3 times its body |
| The import of an OpenAPI file in JSON | 74 times its body plus about 2 MiB |
| The import of an OpenAPI file in YAML | 37 times its body plus 40 MiB |

An MCP request is charged at least 128 KiB, however small its body. An 8 MiB MCP request is charged at least 192 MiB, nearly the whole budget under a 512 MiB limit.

Every route that checks a draft, an agent's `straza__draft_submit` and each background check of a draft are charged against the same budget. A refused draft is not stored. Publishing a draft and a direct change such as a policy apply are not charged, so an admin can still change policy while agents fill the budget.

The answer of a server is charged to its call too, until the agent has it. For a remote MCP server or a REST API server, the charge starts while strazad reads the answer. For a server that runs as a command or in a container, it starts once the answer reaches its call, and nothing is counted before that. An answer that does not fit is dropped, although the call may have run. If strazad drops the answer of a remote MCP server partway through reading it, it also closes that agent session's connection to the server. The agent then reads that the session's other calls in flight there may have run.

Audit uploads, a manifest file in the watched directory and the tool lists and views that strazad reads outside a call are not counted. [Requirements and sizing]({{< relref "reference/requirements-and-sizing.md#requests-in-flight" >}}) gives what each request is charged, and [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) gives the sentences.

Two settings in the table open a gap when you set them to true. `approval.unsignedOwnDecisions` lets an agent that runs as a person approve its own calls with any credential of that person it can read, such as an unexpired ID token. Under enterprise, `apps.allowLoopbackUpstreams` lets the manifest of a remote MCP server or a REST API server reach strazad's own host.

## Read the plaintext warning as your signal


Until you give the enterprise profile a certificate pair, its listener serves plaintext and says so once at boot, whether or not an ingress in front of it terminates TLS. Without such an ingress, that line is your check: while it appears, session tokens and admin API tokens cross the wire unencrypted. The [enterprise demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}) runs without a certificate on purpose, and the log of its server container, `straza-eval-strazad-1`, carries the warning:

```sh
docker logs straza-eval-strazad-1 2>&1 | grep -m1 PLAINTEXT
```

```text
{"time":"2026-09-28T19:21:59.0857078Z","level":"WARN","msg":"serving PLAINTEXT HTTP in the enterprise profile. Set server.tls.{certFile,keyFile} or terminate TLS at your ingress/LB; session tokens and admin API tokens transit this listener. The TLS and exposure guide walks both shapes","docs":"https://docs.straza.ai/guides/operate/tls-and-exposure/"}
```


Once you set `server.tls.certFile` and `server.tls.keyFile`, the line disappears. Behind an ingress that terminates TLS it stays at every boot, because the warning looks only at the profile and the listener's own TLS. Check the ingress configuration there instead.

The standalone profile never prints the line, because its listener defaults to the loopback address. If you rebind a standalone server to a routable address, it serves plaintext without a word. [TLS and exposure]({{< relref "guides/operate/tls-and-exposure.md" >}}) walks both shapes and the public URL that must change with them.

## Gate the metrics endpoint


`/metrics` answers anyone who can reach the main listener. It counts decisions by effect and names MCP servers, sinks and routes, which is too much for an open port. Set `server.metricsToken`, or the variable `STRAZA_METRICS_TOKEN`, and the endpoint requires that value as a bearer token, compared in constant time. After you set it on the server and restart strazad, keep the same value in `METRICS_TOKEN` on the client side, and ask once without the token and once with it:

```sh
curl -s -w '\n%{http_code}\n' http://127.0.0.1:8420/metrics
curl -s -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $METRICS_TOKEN" http://127.0.0.1:8420/metrics
```

```text
{"error":"metrics token required (server.metricsToken)"}

401
200
```

Give Prometheus the same value through `authorization.credentials_file` in its scrape configuration, as [Metrics and alerts]({{< relref "guides/operate/metrics-and-alerts.md" >}}) shows. A token does not make the endpoint fit for a public ingress, so keep scraping it over the private network.

## Pin the approver listener and read the pin back


The phone approval app trusts the approver listener by the key pinned at enrollment and not by a certificate chain, so the pin is what you record and protect. `/version` on the main listener reports it together with the certificate's expiry, without a token. This is the enterprise demo stack's answer:

```sh
curl -s http://localhost:8420/version | jq .approver
```

```text
{
  "public_url": "https://127.0.0.1:8443",
  "tls_spki_pin": "sha256/d9WLGvXRfWEn+KWy49rYsYzBpLq2NErbdeZcc7rE5po=",
  "cert_not_after": "2028-12-26T19:21:57Z",
  "auto_minted": true,
  "cert_file": "/var/lib/straza/approver-tls/cert.pem"
}
```


After every server move or restore, compare the pin with the one your approvers enrolled against. A different pin means a new certificate pair, and every enrolled phone must enroll again, so keep the pair in your backups. By default the enterprise profile mints no pair, because each pod would mint its own, and you set the four `server.approverTLS` settings instead. Before phones enroll again, revoke the old ones, as [Replace the approver certificate]({{< relref "guides/operate/tls-and-exposure.md#replace-the-approver-certificate" >}}) shows.

## Require a managed install for sensitive roles


Attestation has two floors. `governance.minAttestation` is the check-in floor, `managed` by default in the enterprise profile and `none` in standalone, and the gateway enforces the same level from the token on every call. The second floor is a `require` block in a policy rule. Where the check-in floor is below `managed`, one role can demand a managed install for its local tools while another keeps working from a user-mode install. A rule that needs a harness with hooks also lists the harnesses in `require.harness`, as the end of this section shows.

The managed install itself is `straza install --managed --server <server-url> <harness>`, run with sudo, or as an administrator on Windows. It puts the enforcement files in root-owned system paths and lets the server check the hashes they report at check-in. This page shows the server side of it. [Known limits]({{< relref "security/known-limits.md" >}}) says what the `managed` level does and does not prove.


At boot, strazad renders the harness configuration itself and registers the hashes it expects of the hook wiring, so the registry is populated before the first managed client checks in. Hashes of the binary and the configuration count only once you register them with `strazactl attestation add`. A harness for which strazad registers no hooks, such as `exec-wrapper` or `python-sdk`, gets the level `managed` from its managed install alone, until you register a hash that applies to it.

When you pin a binary, leave `--harness` out, as [Pin the agent image's client]({{< relref "guides/operate/best-practices.md#pin-the-agent-images-client" >}}) shows, because a hash for one harness name judges that name alone. On a Mac with the release pkg, the `self` hash is the SHA-256 of `/opt/straza/bin/straza`. That is one universal file for both darwin/arm64 and darwin/amd64, and neither an archive's binary nor a line of `checksums.txt` gives its hash. Take it with `shasum -a 256 /opt/straza/bin/straza` on a Mac that installed the pkg.

This command lists the registered hashes:

```sh
strazactl attestation list
```

```table
ID                                    ARTIFACT           HARNESS      PLATFORM       HASH                                                                     NOTE
01a0e977-8378-7af2-9422-f2045e601d73  hooks.claude-code  claude-code  linux/amd64    sha256:9c41980a2b2a53080582dea2803db20163c142f9415a3ebbc3cbe8c12fa97bb3  harness-config render (strazad 2.0.0)
01a0e977-837f-7af9-a247-79867a3eafeb  hooks.claude-code  claude-code  linux/arm64    sha256:9c41980a2b2a53080582dea2803db20163c142f9415a3ebbc3cbe8c12fa97bb3  harness-config render (strazad 2.0.0)
```

The listing is trimmed to its first two rows, and your own can differ. Each row the server registered itself names a hook wiring artifact, and its note names the render and the strazad version that registered the row. A release that changes the hook wiring registers a new hash.


To set the policy floor, make a copy of the demo stack's `agent-guardrails` set for one new role:

1. Export the set with `strazactl policy show agent-guardrails > managed-tools-guardrails.yaml`.
2. In the file, rename the set to `managed-tools-guardrails`, point `match.roles` at the role `managed-tools` and drop the capture block.
3. Give the rule that opens the local tools a `require` block with its own reason:

```yaml
    - id: local-tools
      require:
        attestation: managed
      reason: "Straza: local tools for this role need a managed, hash-verified install"
      events: [tool.pre]
      tools: [shell.exec, file.read, file.write, file.edit, net.fetch, task.spawn]
      effect: allow
```

Then create the application role, and apply and activate the set:

```sh
strazactl roles create managed-tools --kind application --description "local tools only from a managed install"
strazactl policy apply -f managed-tools-guardrails.yaml
strazactl policy activate managed-tools-guardrails
```

```text
created role managed-tools (01a0b955-4bab-737b-b7ea-d1ff952521a1)
applied managed-tools-guardrails (Off, 01a0b955-4bcc-74c4-9d2e-0612473faade)
published managed-tools-guardrails, it is live now; new snapshot d14326a6ef234c280f76e9262f87935ebeeb7cfa23a0dac49a42f0e6f595f5a7
```


A simulation proves the floor without a client. A session from a user-mode install attests as `advisory` at best, and one from a managed install attests as `managed`:

```sh
strazactl policy simulate --roles managed-tools --tool shell.exec --command "git status" --attestation advisory
strazactl policy simulate --roles managed-tools --tool shell.exec --command "git status" --attestation managed
```

```text
This call would be denied.
Decided by rule local-tools in policy managed-tools-guardrails: Straza: local tools for this role need a managed, hash-verified install.
```

```text
This call would be allowed.
Decided by rule local-tools in policy managed-tools-guardrails: Straza: local tools for this role need a managed, hash-verified install.
```

Both answers are cut after the second line, and the rest names the subject, the snapshot and the wire fields. The reason travels with the deny, so an agent on an unmanaged machine reads why its shell stopped working.


An agent without hooks can reach `managed` too. When the rule is meant for harnesses with hooks, list them beside the level:

```yaml
      require:
        attestation: managed
        harness: [claude-code, codex, gemini]
```

Add the list after the two simulations. A simulation carries no harness, so a rule with this list denies both.

## Scope every admin API token


An admin API token acts as itself and not as a person. strazad shows it once and stores only its hash. Give it only the areas that the system behind it needs. A scope is `area:read` or `area:write` over the areas that [Delegated admin]({{< relref "guides/operate/delegated-admin.md" >}}) lists, `drafts` among them, and `full` is the root credential.

Areas are all a token can carry. That guide also delegates a single MCP server through a role, which your IGA tool assigns to a person and never to a token, so no long-lived credential can quietly become a server's admin.

You mint a token in the console under Settings, API tokens. From a terminal, `strazactl api-token create` runs on a token that holds `tokens:write`, which is root-equivalent. This example mints a token with a lifetime for a SIEM collector that only reads the audit chain:

```sh
strazactl api-token create --name siem-collector --scope audit:read --ttl 720h
```

```text
id:      1ff50659-4aeb-45f7-b8ed-452840751869
name:    siem-collector
scope:   audit:read
expires: 2026-10-28 20:14 UTC
token:   wat_QnKSWl...

Store this token now. It is not retrievable again.
```

The token value here is cut after its first characters. Put the printed token in `ADMIN_API_TOKEN`. Inside its area the token works. One step outside it, the server names the missing scope:

```sh
curl -s -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $ADMIN_API_TOKEN" 'http://localhost:8420/v1/admin/audit?limit=1'
curl -s -w '\n%{http_code}\n' -H "Authorization: Bearer $ADMIN_API_TOKEN" http://localhost:8420/v1/admin/policies
```

```text
200
{"error":"this admin API token lacks the scope policy:read, which this route needs. A token's scopes cannot be changed, so mint one that holds it in the console under Settings, API tokens, or with strazactl api-token create --name NAME --scope policy:read."}

403
```


`strazactl api-token list` shows every token's scope, expiry and last use, so an unused token with a wide scope stands out. You revoke a token with one command:

```sh
strazactl api-token revoke 1ff50659-4aeb-45f7-b8ed-452840751869
```

```text
revoked the admin API token 1ff50659-4aeb-45f7-b8ed-452840751869, matched by its id.
```

On its next request, a revoked token gets status 401 and `{"error":"admin API token rejected: this token is unknown, expired or revoked. Mint a new token in the console under Settings, API tokens, or ask a Straza administrator to mint one. Then set STRAZA_API_TOKEN, or the token setting of the connector that sent this request, to the new token."}`.


When strazad cannot read a token from its database, it refuses the request with status 503 and `Straza could not check this admin API token, because its database did not answer, so it refused the request. Try again in a moment. If this keeps happening, ask a Straza administrator to check strazad's log, which names the cause under request id <id>.` A real token and a forged one get the same answer, so an outage tells nobody whether a token exists. The token keeps working once the database answers again, so there is nothing to mint.

## Rotate the identity manager's token


Your IGA tool, such as midPoint, writes people and role membership with an admin API token that has the scopes `scim:read,scim:write`. strazad stores it as a SHA-256 hash and shows it once. To rotate it with no gap in provisioning, mint a new token, move the IGA tool to it, and revoke the old one, in that order. On the enterprise demo stack the live token is named `midpoint`. This example leaves that one in place, mints a second one and revokes it again:

```sh
strazactl api-token create --name identity-manager-rotation --scope scim:read,scim:write
```

```text
id:      7db165d8-00cb-4cb9-87e3-d19931d1a07f
name:    identity-manager-rotation
scope:   scim:read,scim:write
expires: never
token:   wat_eB9_Pe...

Store this token now. It is not retrievable again.
```

Paste the value into the IGA tool's connector and wait until `strazactl api-token list` shows a LAST USED time on the new token. Then revoke the previous token by its id. The example uses the id of its own token:

```sh
strazactl api-token revoke 7db165d8-00cb-4cb9-87e3-d19931d1a07f
```

```text
revoked the admin API token 7db165d8-00cb-4cb9-87e3-d19931d1a07f, matched by its id.
```

`strazactl api-token list` no longer carries the revoked token. The [midPoint]({{< relref "guides/connect-identity/midpoint.md" >}}) and [Generic SCIM]({{< relref "guides/connect-identity/generic-scim.md" >}}) guides show where the value goes in the IGA tool.

## Rotate the session signing key


strazad signs every session token and approver device token with one Ed25519 key that it keeps in its store. You rotate it with one command. The rotation runs in two phases, so no replica ever signs with a key that another replica has not seen yet:

```sh
strazactl signing-keys rotate session
```

Its answer is two sentences. The first names the new key, `Staged a new session signing key <kid>.`, and the second gives the timings, `It becomes the signing key in about 1 minute, and the previous key stops verifying about 30 days after that.`

At once, the new key is stored as staged and published in the JWKS. Every replica reloads its keys every 30 seconds. After two of those intervals, one replica promotes the staged key to active and marks the previous key retiring. A retiring key still verifies, so the switch cuts off no live token. The old key is retired 30 days and one interval after it stopped signing. That wait follows `governance.deviceTokenTTL` and never drops below 30 days, the longest an approver device token of an earlier version lives. An old device credential, which strazad no longer issues, is refused with the reason.

Running the command again while a key is staged returns the same key, so a repeated command never piles up keys. Each step writes one `straza.audit.admin` record:

| Action | Written by | What it names |
|---|---|---|
| `signing-keys.rotate` | Each run of the command | Purpose `session`, the kid of the staged key and the administrator who ran the command |
| `signing-keys.promote` | The promotion | `kid` for the new key and `previous_kid` for the key that signed until then |
| `signing-keys.retire` | The retirement | `kid` for the old key |

The last two name no administrator, because the server made the change by itself, and each is written once for the whole deployment. A deployment with several replicas needs nothing more, and a replica that restarts loads the current key set from the store.


The command names the purpose because a second key rotates almost the same way. `strazactl signing-keys rotate client_assertion` creates or rotates the key that signs agents' clients in at your identity provider and, when `identity.entra` is set, strazad in to Microsoft Graph. Its first answer gives the key document's address, which you register at your identity provider as the JWKS URL. This key can sign in as any agent, so only a full administrator may run the command: the role `straza-admin` or an admin API token with the scope `full`, and never a session that a coding harness checked in.

Unlike the session key, a staged client assertion key never promotes itself. You promote it:

1. If an Entra agent blueprint uses the key, upload its certificate there first. When `identity.entra` is set, upload it to the Straza service app in Entra too. `strazactl signing-keys certificate client_assertion <kid>` prints the certificate.
2. At the earliest a minute after the rotate, make it the signing key with `strazactl signing-keys promote client_assertion <kid>`.
3. Confirm the promotion with `strazactl signing-keys list`, which shows every key with its purpose, its status and when its certificate expires.

When a client assertion key may have been copied, retire it:

1. Run `strazactl signing-keys retire <kid>`, which takes the key out of the key document on every replica within 30 seconds. The list confirms the retirement too.
2. If that was the key that signs, nothing is left to sign with. Run the rotate command right after and promote the new key a minute later.
3. Your identity provider may still hold the retired key in its own cache. Clear that cache, or remove the JWKS URL from the agents' clients there.
4. Remove the key's certificate from every Entra blueprint that holds it and from the Straza service app in Entra.

Every create, rotate, promotion and retirement leaves one `straza.audit.admin` record with the purpose and the kid, and the promotion names the administrator who made it.

## Back up the keys that are also identities


Three files cannot be regenerated for free, because stored credentials or enrolled clients depend on them:

| Key | If you lose it |
|---|---|
| The sealing key, which opens the signing keys and every stored credential | strazad does not start, and every stored credential is unreadable |
| The approver TLS pair behind the pin above | Every phone must enroll again |
| The WebPush key that browser subscriptions are bound to | Every browser push subscription ends until the browser registers again |

[Backup and upgrade]({{< relref "guides/operate/backup-and-upgrade.md" >}}) lists where each lives per profile and how to restore it, and [Keys, certificates and tokens]({{< relref "security/keys-certificates-and-tokens.md" >}}) lists every other key and token.

## Send the audit stream off the box


The hash chain proves that no record was edited in place. By itself it cannot defeat an attacker who owns the database and rewrites every later record too. A sink puts a copy where that attacker cannot reach, as a signed webhook or a file, and retries through an outage.

The stream keeps undelivered events up to `events.auditStreamMaxAge` and `events.auditStreamMaxBytes` and then discards the oldest. A recorded prompt or reply leaves it after `governance.captureRetention`. Size these settings for the longest receiver outage you plan for, and keep the store's hash chain as the record. With its optional overlay `compose.siem.yaml`, the enterprise demo stack forwards into Elasticsearch, and the list shows the sink's health:

```sh
strazactl sinks list
```

```table
NAME     TYPE     TARGET                                          BACKLOG  PARKED  DELIVERED  LAST ERROR
elastic  webhook  http://elasticsearch:9200/straza-events/_doc?…  0        0       479        -
```

Alert on a growing backlog or a parked count above zero. LAST ERROR keeps the most recent failed delivery, with its time in UTC, even after later deliveries succeed, so read it together with the other two. The dash here means no failed delivery since boot. [Sinks and SIEM]({{< relref "guides/audit/sinks-and-siem.md" >}}) adds a sink and replays a parked event.

## Put hookless agents in the sandbox profile


On an open machine, `straza exec` governs a process only as far as a user-mode hook does, because the same process can call the kernel without the wrapper. The sandbox image narrows that to seven executables. Its `/bin/sh` is the wrapper, the root filesystem is read-only, the writable mounts are noexec and capabilities are dropped. Three things stay open inside the image:

- Computation in the agent's own interpreter is not governed.
- The agent can run the real shell, `/straza/real/sh`, without a decision.
- The shipped compose file leaves the container's network routable. Set `internal: true` on its network and attach only strazad, as the comments in `deploy/sandbox/compose.yaml` describe.

Build the image and run your agent inside it as [Hookless processes]({{< relref "guides/govern-an-agent/hookless-processes.md" >}}) shows. Keep the image's allowlist at what shipped, since the agent can run every binary you add directly and no rule reaches that.

## Keep MCP servers behind the gateway


An MCP server that a person adds to a harness's own configuration does not pass through the gateway. The hook decides its calls and denies them unless a rule allows that server, and its credential sits on that machine. Register every MCP server that holds a credential in Straza, so the gateway decides its calls and the credential stays on the server.

On Claude Code, a managed install also writes an exclusive managed MCP file, so the harness loads only the servers named there. For agents that run on Kubernetes, [Deployment best practices]({{< relref "guides/operate/best-practices.md" >}}) closes the network paths to a server as well.

## Keep admin API tokens away from agents


strazactl keeps no login, so no admin credential sits on a machine unless someone puts an admin API token there. An AI agent that runs as a person can read whatever that person leaves in its reach, and with a token that holds `identity:write` it could assign `straza-admin` to any person. Never put a token where an agent runs as you: not in a shell profile, not in a file an agent can read, not in a terminal an agent shares. Give a token for a terminal the scopes the work needs and the shortest lifetime the console offers, 1 day, and revoke it when the work is done. Keep an automation token in your secret store. A `~/.straza/credentials.json` that an older strazactl wrote works nowhere and can be deleted. Review the enrolled approval devices regularly:

```sh
strazactl approvers list
```

Revoke a device nobody recognizes with `strazactl approvers revoke` and its ID.


Keep `approval.unsignedOwnDecisions` at its default, false. Then a person's decision on their own request counts only when an enrolled phone or browser signs it, and a decision from the console or Slack is refused.

## Undo {.nostep}


- To open the metrics endpoint again, remove `server.metricsToken` and restart strazad.
- The policy floor takes three commands: `strazactl policy deactivate managed-tools-guardrails`, then `strazactl policy delete managed-tools-guardrails --yes` for the set and `strazactl roles delete managed-tools --yes` for the role.
- A revoked token cannot be restored, so mint a new one.
- A staged signing key cannot be withdrawn either. It is promoted on schedule, and the previous key retires when the credentials it signed have expired.
