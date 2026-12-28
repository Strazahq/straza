---
title: Any MCP client
description: Your MCP client reaches its tools through the Straza gateway, and you have seen what the gateway answers when it allows a call and when it holds one for a person.
summary: >-
  An MCP client without hooks reaches its tools through `straza mcp`, a stdio proxy to the
  Straza gateway, and its config holds no credential. The gateway serves each session the tools
  its roles reach and decides every call against policy. It holds a gated call open until a
  person decides or the wait runs out.
pagetype: how-to
weight: 50
draft: false
tested:
  version: v1.1.0
  platform: A Linux container against the demo stack, as a person who holds the seeded developer and demo-tools-readers roles, with a script that signed the approval the way a browser set up to approve does. The standalone notes come from an earlier run against a standalone server
  date: 2026-09-28
applies_to: both
who: The person at the machine where the MCP client runs
where: Terminal and a browser
steps: true
keywords: mcp client gateway tier 2 straza service socket
---


You connect an MCP client that has no hooks to the Straza gateway, on the machine where the client runs. At the end, the client reaches its tools through the gateway, and you have seen what the gateway answers when it allows a call and when it holds one for a person.


The client talks to the gateway in place of the upstream MCP servers. The gateway checks the session, serves each role its own tool catalog and decides every `tools/call` against policy. It also resolves the upstream credential in memory and audits the result. Because the decision, the catalog and the credential all stay on the server, the gateway holds at a boundary with no code on the agent's side. It cannot see what the agent does outside MCP, so a gateway-only setup governs MCP servers and leaves local commands ungoverned.

## Before you start {.nostep}


- This machine enrolled, with `straza service` running, as [Enroll a machine]({{< relref "guides/govern-an-agent/enroll-a-machine.md" >}}) shows. The service runs on Linux, macOS and Windows.
- An MCP client that can start a stdio MCP server.
- A role that gives you a catalog. The example runs as a person who holds the seeded `developer` and `demo-tools-readers` roles of the [demo stack]({{< relref "evaluate/try-it-on-the-demo-stack.md" >}}), against `http://127.0.0.1:8420`. Put your own server's address in its place.
- A session at or above the server's `governance.minAttestation`, because the gateway refuses one below it. The enterprise profile sets that minimum to `managed`, as [Attestation levels]({{< relref "guides/govern-an-agent/enroll-a-machine.md#attestation-levels" >}}) explains.


On a standalone server you sign in as a local user. Its catalog starts with `straza__whoami` alone, because a fresh standalone server has no MCP servers.

## Register the proxy in your client


Register `straza mcp` as a stdio MCP server in your client. The client's config then carries no credential at all, and neither does the proxy. It passes the client's messages to `straza service`, which keeps the rotating session token and its proof on the wire and joins the session of the harness window that started the proxy, or a live one.

Its `--harness` flag names the harness the session checks in under. Without the flag it takes the `STRAZA_HARNESS` environment variable, and without that it uses `claude-code`. With a server name, such as `straza mcp views-demo`, the proxy serves that one server with its own tool names and views, as [Show MCP Apps views]({{< relref "guides/serve-mcp-apps/show-views.md" >}}) shows.

{{< details summary="When Straza is not ready as your client starts" >}}

If the Straza service is not running, busy or slow when your client starts the proxy, the proxy stays up. In a harness window it also stays up while the Straza server does not answer. A server error from something in front of it, such as Cloudflare's 521 or 524, counts as no answer. It waits about 10 seconds, then answers the client with no tools, and adds the tools once it connects. Your client shows them if it acts on the `tools/list_changed` notice. The proxy writes the reason to the client error log, which `straza logs` prints. A client that started this way did not get the instructions Straza passes on when a client connects, so restart the client once the tools are there if your servers send any.

The proxy still ends when the machine is not enrolled, when the gateway refuses the session, and when the session needs a check-in while the machine cannot reach your server. In a window with Straza's hooks it waits in that last case and tries again. Fix the cause, then reconnect the straza server in your client.

{{< /details >}}



## Check the catalog over stdio


A short exchange over stdin shows the handshake and the catalog without a client. The `sleep` holds the pipe open while the replies come back, the way a real client holds it open.

{{< command terminal="Terminal" purpose="on the client's machine" >}}
```sh
{ printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"stdio","version":"1"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'; sleep 5; } | straza mcp --harness claude-code
```
{{< /command >}}

{{< see >}}An `initialize` answer from the server named `straza`, then a `tools/list` answer with the tools your roles reach.{{< /see >}}

```text
{"jsonrpc":"2.0","id":1,"result":{"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-06-18","serverInfo":{"name":"straza","version":"v1.1.0"}}}
{"jsonrpc":"2.0","id":2,"result":{"tools":[{"description":"Echoes back the input string",...,"name":"demo-tools__echo"},...,{"description":"Returns the sum of two numbers",...,"name":"demo-tools__get-sum"},...]}}
```

The `tools/list` reply is trimmed here. In full, it lists the tools of every MCP server these roles reach, and a tool a policy denies is absent from it. Each tool keeps the title, description and annotations its server sent, its output schema when that is a plain object schema with no references and no patterns, and its `_meta` without the view link keys `ui` and `ui/resourceUri`. The servers' instructions go in the `initialize` answer.

{{< details summary="A server's instructions" >}}

An MCP server may send instructions for the agent when a client connects, such as `call skill_list first`. Straza passes them on in the `instructions` member of the `initialize` answer. The answers on this page leave that member out. Through a server's own endpoint, such as `straza mcp views-demo`, you get that server's text as the server sent it. Through `straza mcp` with no server name, you get one block for each server that sends instructions and has at least one tool in your catalog, in name order. Each block opens with a line such as `The MCP server midpoint sends the instructions quoted below for its tools, whose names start with midpoint__:`. The server's text follows as a quote, with `>` at the start of each line, so a server's text cannot pass as another server's block or as Straza's own words. When no server sends instructions, the answer has no `instructions` member. Straza withholds a server's text that is over 4,096 bytes or that holds the credential Straza injects for that server.

Your client keeps the instructions it got when it connected, so restart it after a server changes them.
{{< /details >}}


With no MCP servers installed on a standalone server, the second line lists `straza__whoami` alone. The two calls below then need an MCP server you install and give a role access to first, because neither `demo-tools` nor its approval rule exists outside the demo stack.

## Call a tool


Behind the proxy, the gateway speaks streamable HTTP at `POST /mcp` on your server, and each request carries the session token. A token that `straza service` holds is bound to the service's key, so every request with it also needs a fresh proof from that key, and a copy of it works nowhere else. Each token lives 300 seconds, and the service renews it for `straza mcp`. The service never hands a session token to a client, so connect clients through the proxy.

The requests below show the gateway's answers on the wire, recorded with a bearer session token that `$STRAZA_SESSION_TOKEN` stands for. To send one yourself, send it through the service's socket instead. The service takes the harness from the `Straza-Harness` header, uses a live window's session or else one that belongs to no window, and adds the token and its proof. After a revoke, with no live window left, it answers 403 with the `session revoked` sentence in `error` until a new session starts.

```sh
curl -s --max-time 15 --unix-socket "$STRAZA_HOME/service.sock" -X POST http://straza-service/local/v1/mcp \
  -H 'Straza-Harness: claude-code' -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"demo-tools__echo","arguments":{"message":"hello from any MCP client"}}}'
```

With the service run for the whole machine, the socket is `/run/straza-service/service.sock` on Linux and `/opt/straza/run/service.sock` on macOS. On Windows it is the named pipe `\\.\pipe\straza-service`, which `curl` cannot send to.


An allowed call runs upstream and returns its result.

```sh
curl -s --max-time 15 -X POST http://127.0.0.1:8420/mcp \
  -H "Authorization: Bearer $STRAZA_SESSION_TOKEN" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"demo-tools__echo","arguments":{"message":"hello from any MCP client"}}}'
```

```text
{"id":3,"jsonrpc":"2.0","result":{"content":[{"type":"text","text":"Echo: hello from any MCP client"}]}}
```


{{< details summary="The handshake and the catalog over HTTP" >}}
The same `initialize` over HTTP names the gateway itself:

```sh
curl -s --max-time 15 -X POST http://127.0.0.1:8420/mcp \
  -H "Authorization: Bearer $STRAZA_SESSION_TOKEN" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'
```

```text
{"id":1,"jsonrpc":"2.0","result":{"capabilities":{"tools":{"listChanged":true}},"protocolVersion":"2025-06-18","serverInfo":{"name":"straza-gateway","title":"Straza MCP Gateway","version":"v1.1.0"}}}
```

A `tools/list` returns the same catalog as the proxy, including `demo-tools__echo`, `demo-tools__get-sum` and the `midpoint__*` and `straza__approval_*` tools:

```sh
curl -s --max-time 15 -X POST http://127.0.0.1:8420/mcp \
  -H "Authorization: Bearer $STRAZA_SESSION_TOKEN" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
```
{{< /details >}}

## Approve a held call


A call that a rule holds for approval does not answer at once. The gateway keeps the connection open until a person decides, the rule's window ends, or `approval.gatewayHoldSeconds` passes, whichever comes first. That setting is 120 seconds by default.

Here `get-sum` needs a yes from the person behind the agent. This example runs as a person with no sponsor, so the call waits for that person's own confirmation. Give the client more time than the window, which is two minutes on this rule.

```sh
curl -s --max-time 130 -X POST http://127.0.0.1:8420/mcp \
  -H "Authorization: Bearer $STRAZA_SESSION_TOKEN" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"demo-tools__get-sum","arguments":{"a":2,"b":3,"_straza_justification":"checking the gateway"}}}'
```


While the command waits, open `/self-service/approvals` on the same server in a browser you set up to approve, and approve the request. **Review** opens the request, and **Approve** in it decides.

{{< clicks "Review" "Approve" >}}

[Approve in the browser]({{< relref "guides/approve/browser.md" >}}) shows how to set up the browser, and an enrolled phone shows the same request.

{{< see >}}The call returns the moment you decide, with the tool's result.{{< /see >}}

```text
{"id":4,"jsonrpc":"2.0","result":{"content":[{"type":"text","text":"The sum of 2 and 3 is 5."}]}}
```

In the example, a script enrolled a key as the self-service page does and signed the approval. The request's record then named the person as the decider and `browser` as the channel, with the reason given.

The console refuses a decision on your own request, because an agent on your machine could make the same call. Only a device that signs confirms it, unless the operator sets `approval.unsignedOwnDecisions`. [Approve in the console]({{< relref "guides/approve/console.md" >}}) covers each place a person decides.


When nobody answers within the window, the call comes back as a tool-level error that the model can read. The same call made again opens a new request.

```text
{"id":4,"jsonrpc":"2.0","result":{"content":[{"type":"text","text":"Straza: approval request expired after 120s with no decision (ref 01a0e9a3-acb2-7b53-af02-710d6f946c30)"}],"isError":true}}
```

An AI agent's call waits the same way for the person behind the agent, its sponsor. A rule that names an approver role sends the request to whoever holds that role. When the hold ends before the rule's window does, the call answers that the approval is pending, and [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) quotes that answer and the approval tools an agent uses to follow it.

## When the gateway refuses {.nostep}


The gateway fails closed. A call with no token is rejected before any tool is considered:

```sh
curl -s --max-time 15 -X POST http://127.0.0.1:8420/mcp \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":5,"method":"tools/list"}'
```

```text
{"error":"missing session token"}
```

A revoked token is refused too. When a token's attestation is below the configured minimum, the gateway refuses it with the level it needs. Because the upstream credential stays on the server, the gateway governs the call itself, so it holds even for a client you do not control.


A request whose `Origin` header names a web page at any address but Straza's own gets 403 before its token is read, so a page in a browser cannot call the gateway. A client that sends no `Origin` header, such as `curl` or `straza mcp`, passes. An `MCP-Protocol-Version` header other than `2025-06-18`, `2025-03-26` or `2024-11-05` gets 400 on every request but `initialize`. A message without an `id`, or with a null one, is never run, not even a `tools/call`, and the gateway answers it with 202 and an empty body.

## Next {.nostep}

- [MCP servers and the gateway]({{< relref "concepts/mcp-apps-and-the-gateway.md" >}}) explains the catalog, the credentials and the decision behind each answer.
- [What the agent reads back]({{< relref "guides/govern-an-agent/what-the-agent-reads-back.md" >}}) lists every answer the model can get from Straza.
