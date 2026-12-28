# File Send, v1beta1

Status: **beta**. The reference implementation of the forms on this page is
`internal/filesend`, which both sides use.
Schemas: `file-object.schema.json` for the file object and
`send-file-data.schema.json` for the data of the answer "send the file".
Examples: `examples/`.

Revision 1 (2026-12-23): the first version.

A tool of a REST API server can take a file from the agent's machine
(spec/app-manifest, section 9.7). The agent names a path, and this page says
how the file gets from there to the gateway: one request that carries only
the file's name, type, size and SHA-256, and a second one with the bytes once
the call may run. No side keeps the file.

Words MUST/SHOULD/MAY are RFC-2119. Three programs take part:

- The **client** runs as the agent's user and can open the file. In Straza it
  is `straza mcp`.
- The **service** holds the machine's credential and passes requests on. In
  Straza it is `straza service`.
- The **gateway** decides the call and sends the file to the API. In Straza
  it is `strazad`.

## 1. The steps

1. The agent calls the tool with a path. The client opens the file, works out
   its size, its type and its SHA-256, and sends the call with a file object
   in place of the path.
2. The gateway decides the call as it decides every call, and waits for an
   approval when the call needs one. When the call may run, it answers "send
   the file".
3. The client sends the same call once more, with the files behind it.
4. The gateway decides again from the start. Then it passes the bytes on to
   the API as they come, and checks the type, the size and the SHA-256. It
   lets the end of each file go only when that file fits and the call may
   still run, and uses the approval before the end of the first one. On any
   fault it breaks the request to the API off, so the API never gets the
   whole request.

A gateway keeps nothing between the two requests, so any replica can take
either of them.

## 2. The headers

| Header | Sent on | Value |
|---|---|---|
| `Straza-Files` | Every POST of a client that can send files, the second request included | `1` |
| `Straza-File-Session` | The second request | The `session` of the answer "send the file" |

A gateway MUST treat a request without `Straza-Files`, or with another value,
as one of a client that cannot send files.

`Straza-File-Session` is for the service. The service sends the second
request under the session the header names, as long as it holds that session,
and it MUST remove the header. It refuses the request when that session was
revoked, and picks the session as for any other request when it does not know
the id. A gateway MUST NOT read the header, because the session of a request
is the one of its token.

A client that goes through the service MUST send the header. Without it the
service picks the session as for any other request. That can be another
session than the one of the first request, and an approval that a call waited
for counts for its own session alone. A client that speaks to the gateway
itself needs no such header. It sends both requests with a token of the same
session.

## 3. The file object

A file object stands in the arguments in the place of each marked string that
the agent gave a path for:

```json
{"id":"f1","name":"app.aab","mimeType":"application/zip","size":26100000,"digest":{"algorithm":"sha-256","value":"OMV1R93Cn_41bv2dal55D0BBXQAmEhoz7TcnFHTnQz0"}}
```

It holds exactly these members, spelled like this. They are the members of
`FileInput` in the draft file extension of MCP,
`io.modelcontextprotocol/files`, without its inline `data`.

| Member | Value |
|---|---|
| `id` | `f1` to `f10`, by the order of section 3.1. |
| `name` | The last part of the file's path: 1 to 255 bytes of UTF-8, not `.` or `..`, without a control character, a double quote, a slash or a backslash. |
| `mimeType` | The file's type in lower case and without parameters, as section 3.3 reads it. |
| `size` | The file's length in bytes, a whole number from 0 to 5,368,709,120 without a fraction or an exponent. |
| `digest` | `algorithm` is `sha-256`, and `value` is the SHA-256 of the file's bytes as base64url without padding, 43 characters. |

A gateway MUST take every value as the client's word. It checks the type, the
size and the digest against the bytes that arrive, and it MUST NOT use the
name as a path.

### 3.1 The order of the files

The files of a call have the ids `f1`, `f2` and so on in one order, so that
the same call always gives the same arguments. An approval that counts for the
arguments then fits both requests, and it fits a ticket that was asked for
ahead of the call. The order goes through the arguments from the top: the
properties of an object by the bytes of their names, the entries of a list by
their index, and what lies inside a value before the value after it.

A call holds at most 10 files.

### 3.2 A ticket ahead of the call

In a call of `straza__approval_request` the arguments of the tool stand under
`action.args`. The client puts the same file objects there, with the order of
section 3.1 counted inside `action.args`, and the gateway holds them against
section 4 as well. That call carries no file, and no second request follows
it.

### 3.3 The type of a file

The type comes from the first 512 bytes of the file, or from all of a shorter
one. Both sides read what these bytes show with the algorithm of the WHATWG
MIME Sniffing Standard, as `http.DetectContentType` of Go 1.26 runs it, and
leave out the parameters of the answer. The answer is a known format,
`text/plain`, `text/html` or `text/xml` for text, or
`application/octet-stream` for bytes that it cannot read.

The tool's mark lists the types it takes. The file's type is the first entry
that the file fits:

| Entry | Fits when the bytes show |
|---|---|
| `*/*` | Anything. The type is what they show. |
| A wildcard such as `image/*` | A type of that kind. The type is what they show. |
| A text type: `text/*` types, types that end in `+json`, `+xml` or `+yaml`, and those listed below | `text/plain`, `text/html` or `text/xml` |
| A type whose files are zip files: types that end in `+zip`, and those listed below | `application/zip` |
| A type that the algorithm knows, by its own name or by another one listed below | That type |
| `audio/mpeg`, `video/mp4`, `audio/mp4`, `audio/x-m4a`, `video/x-m4v` and `video/quicktime` | Their type, or `application/octet-stream`, because the algorithm knows only some of these files |
| Every other type, such as `image/heic` | `application/octet-stream` |

- The other text types are, under `application/`: `json`, `x-ndjson`,
  `jsonl`, `xml`, `xml-dtd`, `yaml`, `x-yaml`, `toml`, `javascript`,
  `x-javascript`, `ecmascript`, `typescript`, `sql`, `graphql`, `x-sh`,
  `rtf`, `x-tex`, `x-latex` and `x-subrip`.
- The other zip types are, under `application/`: `zip`, `x-zip`,
  `x-zip-compressed`, `java-archive`, `x-java-archive`,
  `vnd.android.package-archive`, `x-ios-app`, `x-xpinstall`,
  `vnd.google-earth.kmz`, `vnd.apple.pages`, `vnd.apple.numbers`,
  `vnd.apple.keynote`, and every type that begins with
  `vnd.openxmlformats-officedocument.`, `vnd.oasis.opendocument.`,
  `vnd.ms-word.`, `vnd.ms-excel.` or `vnd.ms-powerpoint.`. `model/3mf` is one
  too.
- The other names of a known type are:

| The bytes show | Names that fit as well |
|---|---|
| `image/x-icon` | `image/vnd.microsoft.icon` |
| `image/bmp` | `image/x-ms-bmp` |
| `audio/aiff` | `audio/x-aiff` |
| `audio/midi` | `audio/x-midi` |
| `audio/wave` | `audio/wav`, `audio/x-wav`, `audio/vnd.wave` |
| `application/ogg` | `audio/ogg`, `video/ogg` |
| `video/avi` | `video/x-msvideo` |
| `video/mp4` | `audio/mp4`, `audio/x-m4a`, `video/x-m4v`, `video/quicktime` |
| `video/webm` | `audio/webm`, `video/x-matroska` |
| `application/x-gzip` | `application/gzip` |
| `application/x-rar-compressed` | `application/vnd.rar` |

An empty file shows `text/plain`. The check knows formats and not meanings:
any zip file passes as an app bundle, and any text file, a key file included,
passes where a tool takes text.

The gateway MUST work the type out from the bytes in the same way and refuse
a file whose `mimeType` is another one. A client could otherwise name any
type that a wildcard covers.

## 4. The first request

The first request is an ordinary `tools/call` with the header
`Straza-Files: 1` and a file object in the place of each path. It carries no
byte of a file.

Before it asks for an approval or uses one, a gateway MUST refuse a call of a
tool that takes a file when:

- the request has no `Straza-Files: 1` and the call gives a file,
- a marked string holds anything but a file object, such as a bare path,
- a file object breaks a rule of section 3, or its id is not the one of its
  place,
- its `mimeType` is neither an entry of the mark's `types` nor covered by a
  wildcard there, or its `size` is over the mark's `maxBytes`,
- the call holds more than 10 files.

Then it decides the call as every other call. An approval that is there is
looked up and not used. A call that gives no file, on a tool that does not
need one, runs at once as on every tool.

## 5. The answer "send the file"

A call with a file that may run is answered on HTTP 200 with this JSON-RPC
error:

```json
{"jsonrpc":"2.0","id":7,"error":{"code":-31413,"message":"The call may run. Send the file now.","data":{"session":"0199f3a2-6c8d-7e21-9f30-4b5c6d7e8f02","approval":"0199f3a4-1b2c-7d3e-8f40-5a6b7c8d9e0f"}}}
```

- `id` is the id of the request.
- `code` is -31413. The answer is an error and not a result, so that no
  client takes it for the answer of the tool.
- `data.session` is the id of the session that the gateway decided the call
  under, at most 128 printable ASCII characters without a space.
- `data.approval` is the id of the approval that lets the call run. It is
  absent when the call needs none. A client can show it or log it, and does
  not send it back, because the gateway finds the approval by the caller, the
  rule and the arguments of the second request.
- The answer carries a fresh nonce in `DPoP-Nonce`, because an approval can
  take longer than a nonce lasts.

A client ignores a member of `data` that it does not know. It takes -31413
for this answer only on a first request that carried a file object. Anywhere
else it is an error like any other.

The answer has no time limit of its own, because the gateway keeps nothing and
decides the second request from the start. When the call needs an approval,
that approval must still count when the second request arrives, which
`retryTTLSeconds` or `grantTTLSeconds` of its rule limits (spec/policyset).
The upload itself can take longer. A client therefore sends the second request
as soon as it reads the answer. When that request comes too late, the gateway
refuses it with a result and `isError: true`, sends nothing to the API and
asks for no new approval. The client hands the result to the agent, and the
agent's next call begins with a first request again.

## 6. The second request

The client sends the second request when it reads the answer. It goes to the
same path, over HTTP/1.1 and on a connection of its own, with the other
headers of the first request and these:

```
POST <the same path>
Content-Type: multipart/related; boundary=<b>; type="application/json"
Content-Length: <the exact length of the body>
Expect: 100-continue
Straza-Files: 1
Straza-File-Session: <data.session>
```

The body has the call first and then the files in the order of their ids.
Every line that is not part of the call or of a file ends with CR and LF, the
last one too:

```
--<b>
Content-Type: application/json

<the call>
--<b>
Content-ID: <f1>
Content-Type: <the mimeType of the file object>

<the bytes of the file>
--<b>
Content-ID: <f2>
Content-Type: <the mimeType of the file object>

<the bytes of the file>
--<b>--
```

- `<b>` is the boundary: 1 to 70 letters, digits or marks out of
  `'()+_,-./:=?`, in quotes when it holds a mark that a header value needs
  them for. The client makes a new one at random for each request, with
  at least 128 bits, so that no line of the call holds it.
- The call is the JSON-RPC message of the first request with the same
  `params` and a new `id`. The same `params` are the same JSON and not the
  same bytes: the spaces and the order of the members may differ, and a value
  or the order of a list may not. The gateway does not compare the two
  requests, because it keeps nothing of the first one. With other `params` the
  second request is another call, and an approval of the first one does not
  count for it.
- `<f1>` keeps its angle brackets.
- The part of the call carries `Content-Type` and no other header. The part
  of a file carries `Content-ID` and `Content-Type` and no other header.
- A header block, with its empty line, holds at most 4,096 bytes.
- Nothing stands in front of the first boundary or behind the last line.

The client MUST send the bytes from the same open file that it read the size
and the digest from. When the file turns out shorter or longer, it MUST break
the request off.

### 6.1 Sending it

Both the client and the service wait for `100 Continue` for at most 10
seconds before they send the body, and MUST stop sending when a final answer
comes first. The service passes the body on as it comes. It holds no part of
it back for a repeat.

### 6.2 Reading it

The gateway reads the body in this order, and stops at the first fault:

1. Before it reads the body, it checks the proof, the token and the session,
   and whether it has room for one more file.
2. It reads the call under the limits of an MCP request, and holds the form
   of what came against section 6.
3. It decides the call from the start, with the checks of section 4. It MUST
   NOT open an approval or wait for one here. A call that needs an approval
   and has no usable one is refused.
4. For each file, in the order of the ids, it reads the header block, whose
   `Content-ID` and `Content-Type` MUST be those of the file object, and then
   exactly `size` bytes. The boundary MUST follow them. It takes the end of a
   file from `size` and never looks for the boundary in the bytes, so a file
   may hold it.
5. It checks the type on the first bytes, and the size and the digest at the
   end of each file. Then the closing boundary MUST come, and nothing after
   it.
6. Before the end of the first file goes to the API, it checks again that the
   session, the role and the rule still allow the call and that the server and
   its credential are the ones it began on, and uses the approval.
   Before the end of each later file goes, it checks the same and the person
   who approved the call once more, and does not use the approval a second
   time. spec/policyset says from when on the approval's window counts.

The name of a header counts without regard to case, the headers of a part
come in any order, and spaces and tabs around a value do not count. A value
counts byte for byte.

An upload ends when less than 1 MB arrives in a minute. It has no other limit
on its time, and the time limit of the tool starts after the last byte.

## 7. The answers to the second request

| Answer | When | What the client does |
|---|---|---|
| 401, body not read | The proof or the token does not count. | Sends the second request once more, from the first byte of each file. A second 401 goes to the agent. |
| 403, body not read | The session was revoked, or the person or the agent was disabled. | Hands the refusal to the agent. |
| 429 with `Retry-After: 2` and JSON-RPC error -32000, body not read | The gateway has no room for one more file, two files of this person are being sent already, or its memory is full. | Hands the sentence to the agent. The agent may call again. |
| 400 with JSON-RPC error -32600 | The header or the body up to the end of the call is not in the form of section 6. | Hands the refusal to the agent. |
| 200 with a result and `isError: true` | The gateway refused the call: a file object, the policy, or no usable approval. | Hands the result to the agent. |
| 200 with JSON-RPC error -32000 | The upload was broken off after the call was allowed: the type, the size, the digest or the form of a file did not fit, less than 1 MB came in a minute, the approval did not count any more, or the access changed. The sentence says that the API did not get the whole request. | Hands the sentence to the agent. |
| 200 with a result or an error, as for every call | The API answered, or the call failed after the API had the whole request. | Hands it to the agent. |

- A client MUST NOT send the second request again on its own, but for the one
  repeat after a 401. It MUST NOT send a third request when the second one is
  answered with -31413.
- With a 401 the gateway read nothing of the body. The service renews what
  the 401 names, the nonce or the token, before it passes the 401 on, because
  it cannot send the body again itself.
- A call over a limit of an MCP request is answered as a first request over
  that limit is.
- In every row but the last the API never got the whole request. This request
  did not use up the approval when it was refused or broke off before the
  check at the end of its first file, so the same call can still use it while
  its window is open. When it broke off later, the approval is used, because the
  API may have kept that file.
- When the connection breaks without an answer, the call did not run if the
  last byte of the last file was not sent yet. After that the client cannot
  know, and it says so.

## 8. Older versions

- **An older client** sends the bare path and no `Straza-Files`. The gateway
  refuses the call before it asks anybody for an approval, and says that the
  client has to be updated. A client that is no `straza mcp`, such as an agent
  kit that speaks to the gateway itself, reads the same refusal until it sends
  files as this page says.
- **An older gateway** ignores `Straza-Files`. It does not start a server
  whose manifest marks a file (spec/app-manifest, revision 16), so no client
  sees such a tool there, and it never answers -31413.
- **An older service** passes `Straza-File-Session` on to the gateway, which
  does not read it.
- **Who sets the mark.** A gateway that follows this page takes the keyword
  `x-straza-file` out of the tools of every MCP server that is not a REST API
  server, and puts `"ai.straza/files": true` into the `_meta` of each page of
  its `tools/list` answers. A client uses the marks of a page only when that key
  stands there. Without it the page came from an older gateway, which passes the
  schemas of its servers through, so a mark could be a server's own. The client
  then leaves the schemas as they are, the keyword included, and sends every
  argument as text.
- **What the agent's program sees.** A client takes the keyword
  `x-straza-file` out of the schemas of a page that has that key, before it
  hands them to the agent's program.

## 9. Examples

| Folder | What it holds |
|---|---|
| `examples/file-object/` | File objects. |
| `examples/send-file-data/` | The `data` of the answer "send the file". |
| `examples/second-request/` | Second requests. `headers` are the headers of section 6, `files` the file objects of the call in the order of their ids, and `body` the exact body as a JSON string. An invalid one names the rule it breaks in `reason`. |

A `valid-*` example passes every rule, and an `invalid-*` example breaks one.
An example that holds the text "INVALID (semantic)" breaks a rule that the
schema cannot express, so the schema admits it. The field `provenance` says
how a file was made. The bodies are derived from this page and were not
captured from a running gateway: [doc].

Changes follow the additive-change rule in the spec README.
