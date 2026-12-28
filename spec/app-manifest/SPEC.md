# App Manifest, v1beta1

Status: **beta** (it began as v1alpha1, revision 2 added
`limits.timeoutSeconds`, with no wire changes in the beta bump; revision 3,
2026-08-05, tightens the SCHEMA only: `credential.inject.as: header` now
requires `runtime.kind: remote` in the schema, mirroring the parser rule
that always enforced it platform-side. Found by the specoracle agreement
tests: the schema accepted a manifest the parser rejects, violating the
MUST-agree sentence below. No valid document changes shape; no client
roll needed.)
Schema: `app-manifest.schema.json`. Examples: `examples/valid-*.yaml`,
`examples/invalid-*.yaml`. The platform parser MUST agree with the schema on
every example, except one whose header marks it `INVALID (semantic)`: the
schema admits that example and the parser refuses it, because its rule is
one JSON Schema cannot express. Registry-import fixtures live in
`spec/conformance/registry/` (real registry `server.json` captures + golden
imported manifests).

Revision 19 (2026-12-27): an answer in UTF-16 is text (§9.6). Some APIs
serve their reports as CSV in UTF-16 behind a byte order mark, and a
platform that judges every answer as UTF-8 drops them. Only the text
changes. The grammar and the schema stay as they are, and every earlier
valid example parses unchanged. A platform of an earlier revision still
drops such an answer and says that it is no text.

Revision 18 (2026-12-24): a tool of the `rest` kind can send a file to an
address that the API handed out in an earlier answer (§9.8). `request` gains
`address`, which names the hosts and the tools that hand out the address,
and stands in place of `path`. Additive: every earlier valid example parses
unchanged. A platform of an earlier revision finds no path in such a tool,
so it refuses the manifest, and it does not start a server whose stored
manifest holds one. Every replica of a deployment runs this revision before
the first such manifest is published. JSON Schema cannot hold a host against
`baseUrl` or a tool that `from` names against the other tools, so the parser
alone refuses those. Examples `valid-rest-address-*.yaml` and
`invalid-rest-address-*.yaml` (derived from this revision's text, not fired:
[doc]).

Revision 17 (2026-12-24): the kind `service_token` gains the grant
`self_signed`, for an API that has no token address and takes a short token
its caller signs (§3). The block `serviceToken` gains `keyId`, `issuer`,
`subject`, `audience` and `claims`. With `grant: assertion` a manifest may
name `subject` and `audience` too, so the platform can ask for a token that
acts for a person or whose audience is not the token address. Additive:
every earlier valid example parses unchanged. A platform of an earlier
revision refuses a manifest with the new grant when it is published. It
starts a server whose stored manifest holds it, and every call of that
server fails closed. With `grant: assertion` such a platform asks for the
token without `subject` and `audience`, so the token acts for the client
itself. Every replica of a deployment runs this revision before
the first such manifest is published. Examples `valid-rest-self-signed-*.yaml`,
`valid-rest-assertion-subject.yaml`, `invalid-rest-self-signed-*.yaml` and
`invalid-rest-assertion-key-id.yaml` (derived from this revision's text and
from Apple's and Google's published pages, not fired: [doc]).

Revision 16 (2026-12-23): a tool of the `rest` kind can send a file. A body
schema marks a string as a file with the keyword `x-straza-file`, and
`request.encoding` gains `multipart`, `raw` and `related` (§9.7). With `raw`
the body is one marked string, so its top `type` is `string`. How the file
gets from the agent's machine to the platform is spec/file-send. Additive:
every earlier valid example parses unchanged. The mark sits inside `body`
and nowhere else, so a platform of an earlier revision refuses a manifest
that carries it, and does not start a server whose stored manifest does,
because it takes no keyword it does not know in a body. After a step back to
such a platform the server is missing and never half working. Every replica
of a deployment runs this revision before the first such manifest is
published. Examples `valid-rest-file-*.yaml` and `invalid-rest-file-*.yaml`
(derived from this revision's text and from published API descriptions, not
fired against an API or a live platform: [doc]).

Revision 15 (2026-12-13): section 9.6 says that the 401 the platform
answers with an error of its own is a 401 to a request that carried a
credential, the server's or a caller's, and that a redirect would carry
either of them. Only the text changes.

Revision 14 (2026-12-12): section 3 says two things a platform that runs
the kind `service_token` does at the token address. With `grant: secret`
it encodes `clientId` and the stored secret as RFC 6749 section 2.3.1 says
before it builds the HTTP Basic value. With either grant it sends no scope
when `scopes` is empty. Only the text changes. The grammar and the schema
stay as they are, so every earlier valid example parses unchanged.

Revision 13 (2026-12-07): section 9 says what a platform that runs the
`rest` kind does on a call beyond the checks of revision 12. It refuses a
call whose body holds a top-level property named `_method` (§9.4), it sends
the request of a tool that is not `read` at most once and follows no
redirect, it MAY bound the request it builds, it SHOULD refuse a path
argument that holds a backslash, and it hands on an answer only up to the
tool's `maxResponseBytes` (§9.6). Only the text changes. The grammar and the schema stay as they
are, so every earlier valid example parses unchanged.

Revision 12 (2026-12-06): `straza.runtime.kind` gains `rest`, an HTTP API
that the platform calls itself, with one request for each tool the manifest
declares (§9). `straza.credential.kind` gains `service_token`, with which
the platform gets the server's own token at a token address (§3), and the
caller kinds `oauth` and `token` become valid on `rest` too. JSON Schema
cannot state every rule of §9. It cannot tie a place in a path to a key of
`params`, require a tool name to be unique, add the length of
`metadata.name` to the length of a tool name, compare names without regard
to case, compare a header with `credential.inject.name`, or count a
document's bytes. So the examples `invalid-rest-place-without-param.yaml`,
`invalid-rest-name-too-long.yaml` and `invalid-rest-duplicate-tool.yaml`
carry the `INVALID (semantic)` marker: the schema admits them and the
parser refuses them. Additive: every earlier valid example parses
unchanged, and a platform of an earlier revision refuses a manifest that
carries the new kinds, which is the fail-closed answer. A platform of an
earlier revision that reopens a stored manifest drops the `rest` and
`serviceToken` blocks, so every replica of a deployment runs this revision
before the first such server is published. A platform MAY validate the
`rest` kind and refuse to run it. Examples `valid-rest-*.yaml`,
`invalid-rest-*.yaml`, `invalid-service-token-on-remote.yaml` and
`invalid-service-token-with-inject.yaml`. They quote the published
descriptions of the APIs that `THIRD-PARTY.md` names (derived from those
descriptions and the reference parser in internal/manager, not fired
against an API or a live platform: [doc]).

Revision 11 (2026-11-22): section 4 says what `limits.rps` bounds. One
session may make `rps` calls a second to the app, and all sessions of one
user together may make five times that. It also names the rate of an app on
the `remote` runtime that sets none, which is 20. Only the text changes. The
grammar and the schema stay as they are, so every earlier valid example
parses unchanged and no example is added.

Revision 10 (2026-11-08, https://docs.straza.ai/guides/serve-mcp-apps/caller-credentials/):
section 3 gains the case of a provider whose operator configuration names a
Microsoft Entra agent identity blueprint. `credential.agents:
client_credentials` then gives each agent the token of its own Entra agent
identity, and the client id is the Entra agent identity the platform holds
on the verified agent's own record instead of the username. Only the text
changes. The grammar and the schema stay as they are, so every earlier valid
example parses unchanged and a platform of an earlier revision reads every
manifest the same. Example `valid-entra-remote-client-credentials.yaml`
(derived from this revision's text and the reference parser in
internal/manager, not fired against a live platform: [doc]).

Revision 9 (2026-10-24): the `straza:` block gains `git`, which lets an
agent run plain git against a git host through Straza (§8). The block names
the resource server's public base URL, the git host's base URL and the tools
a fetch and a push are decided as. Straza signs a short git grant for the
resource server (spec/grant) only after it decides the grant as a call of
the mapped tool, so a role governs git as it governs any tool. The block
needs the `objects` block, and each mapped tool must be pinned there with
`{argument: <name>}`. The schema requires the objects block. JSON Schema
cannot tie a value of `git.ops` to a key of `objects.tools`, so the example
`invalid-git-tool-not-argument.yaml` carries the `INVALID (semantic)`
marker: the schema admits it and the parser refuses it. Additive: every
earlier valid example parses unchanged, and a platform of an earlier
revision refuses a manifest that carries the key, which is the fail-closed
answer. A platform of an earlier revision that reopens a stored manifest
drops the key, so every replica of a deployment runs this revision before
the first git block is published. Examples `valid-remote-git.yaml`,
`invalid-git-without-objects.yaml` and `invalid-git-tool-not-argument.yaml`
(derived from this revision's text and the reference parser in
internal/manager, not fired against a live platform: [doc]).

Revision 8 (2026-10-19): a block that names its listing tool under
`objects.tools` gives it the reach `all`, and no other (§7). The listing
tool returns every object. A pin of `none` or an argument would let a role
on some objects that binds it read objects the role does not cover today.
A pin of `credential` would do the same once the platform checks a role's
own login, because until then the platform decides `credential` as it
decides `all`. The tool marked `ai.straza/lists-objects` counts as marked
`all` (§7.1). So a block that names another tool as its listing tool cannot
pin the real one looser either: the draft check refuses such a pin while it
can read the server's tools, and the gateway treats it as drift, so only a
role on every object may call that tool. Fired against the eval stack on
2026-10-20: a draft check and a spec validate of a block that
pins `repo_list: none` were refused with the rule's sentence [live]. The
rule tightens the parser and leaves the
schema as it is, because JSON Schema cannot tie a key of `objects.tools` to
the value of `objects.list.tool`. So the example
`invalid-objects-listing-tool-reach.yaml` carries the `INVALID (semantic)`
marker: the schema admits it and the parser refuses it. No earlier example
names its listing tool, so every earlier valid example parses unchanged. A
block stored before revision 8 keeps the reaches it pins until a draft
carries the manifest again. A draft that pins a listing tool to another
reach is refused, with the fix in the refusal.

Revision 7 (2026-10-18): the `straza:` block gains `objects`, which names the
one object type a server's tools act on, the read-only tool that lists those
objects, and how each tool reaches them (§7). A server announces the same
declaration in `ai.straza/*` tool marks, which only pre-fill a draft.
Additive: every earlier valid example parses unchanged, and a platform of an
earlier revision refuses a manifest that carries the key, which is the
fail-closed answer. A platform of an earlier revision that reopens a stored
manifest drops the key, so every replica of a deployment runs this revision
before the first type is pinned. Examples `valid-remote-objects.yaml`,
`invalid-objects-bad-type.yaml`, `invalid-objects-two-forms.yaml` and
`invalid-objects-unknown-reach.yaml`.

Revision 6 (2026-10-01): the exposure block gains `views`, a boolean that
defaults to false, which lets a server show its MCP Apps views (§4). Additive:
every earlier valid example parses unchanged, and a platform of an earlier
revision refuses a manifest that carries the key, which is the fail-closed
answer. The schema now also requires `tools` inside an `exposure` block,
mirroring the parser rule that always refused an exposure block without
tools, so the two agree on `exposure: {views: true}`. No valid document
changes shape. Examples `valid-remote-views.yaml` and
`invalid-views-without-tools.yaml`.

Revision 5 (2026-09-21, https://docs.straza.ai/guides/serve-mcp-apps/caller-credentials/):
`credential.agents` gains the value `client_credentials`, valid with kind
`oauth` only. An agent with no stored sign-in of its own then runs on a token
of its own client at the provider named under `oauth.provider`. The manifest
names nothing else: the token endpoint, the assertion audience and the scopes
come from the operator's configuration of that provider, and a platform MUST
refuse the value at install time when that configuration does not say the
provider trusts the platform's client assertion keys. Additive: every earlier
valid example parses unchanged, and a platform of an earlier revision refuses
a manifest that carries the value, which is the fail-closed answer. Examples
`valid-midpoint-remote-client-credentials.yaml` and
`invalid-client-credentials-on-token.yaml`.

Revision 4 (2026-09-10, https://docs.straza.ai/guides/serve-mcp-apps/caller-credentials/):
`credential.kind` gains `token`, each caller's own pasted token, and the
credential block gains `agents`, what an agent with no row of its own uses on
a caller-kind app. Both are additive: every earlier valid example parses
unchanged. The schema and the parser now refuse a caller kind (`oauth` or
`token`) on a `command` or `oci` runtime, which no shipped manifest used and
which never resolved a credential, because one process is one identity.
Examples `valid-github-remote-token.yaml`, `invalid-token-on-command.yaml`
and `invalid-agents-on-static.yaml`.

Revision 3 (2026-07-21): the `straza.dev` apiVersion and ids and the
`straza:` manifest key replace the pre-release names; document shapes
unchanged. The pre-release ids are a clean break (§6).

Revision 2 (2026-07-14): added `limits.timeoutSeconds` (per-app upstream call
ceiling).

Words MUST/SHOULD/MAY are RFC-2119.

## 1. Document

An App manifest is one YAML document (`apiVersion: straza.dev/v1beta1`,
`kind: App`) that wraps a verbatim MCP-registry `server.json` under `server:`
and adds Straza deployment extensions under `straza:`.

- `metadata.name` MUST be unique per deployment. It is the app's policy
  identity (`apps: [github]` in PolicySet rules) and the gateway namespace
  prefix: tools are served to clients as `<name>__<toolName>`. The name
  pattern forbids `_`, so the `__` separator is unambiguous.
- `metadata.namespace` is informational (the registry namespace).
- `server:` MUST carry `name` and `version` (strings). Implementations MUST
  preserve the rest of the block byte-for-byte semantically (round-trip as
  data, never re-interpret): it is the upstream registry's contract, not
  Straza's.

## 2. Runtime

`straza.runtime.kind` selects exactly one runtime block; the manifest is
invalid when the selected block is absent or another runtime block is present.

| kind | block | transport | lifecycle |
|---|---|---|---|
| `command` | `command: {exec, args, env, workdir}` | stdio child process | managed: restart with backoff, log ring |
| `remote` | `remote: {url, auth}` | streamable HTTP | none: health via MCP ping |
| `oci` | `oci: {image, sandbox, env}` | stdio in container | managed (platforms without a container backend MUST validate, MAY refuse to start) |
| `rest` | `rest: {baseUrl, headers, tools}` | HTTP requests the platform makes | none (a platform that does not run the kind MUST validate it, MAY refuse to run it) |

A `rest` server runs no MCP server: the platform serves the tools the block
declares and makes one HTTP request for each call (§9, revision 12).

`remote.auth` defaults to `inject`: the gateway adds the credential per
`straza.credential`. `passthrough` is reserved for EMA/ID-JAG token exchange
(v1.5); v1beta1 platforms MUST treat it as "no injection". In every mode the
gateway MUST NOT forward client-supplied `Authorization` headers upstream.
The client's bearer token is the Straza session token and never leaves the
gateway.

## 3. Credential

`straza.credential.kind`: `none` (default), `static` (the server's shared
secret, one row for the server and an override per role, resolved by the
credential broker), `oauth` (each caller's own grant through a configured
provider; a platform without a connect flow MUST validate and MUST fail
calls closed while no grant exists), `token`
(each caller's own pasted token, sealed under the caller's id, revision 4),
or `service_token` (the server's own token, which the platform gets at a
token address with the server's secret, revision 12, or signs itself with
it, revision 17).
`oauth` and `token` are the caller kinds.

- A caller kind is valid on the `remote` and `rest` runtimes only. A
  `command` or `oci` server is one process with one environment and
  therefore one identity, so a manifest that pairs a caller kind with either
  MUST be refused, and a platform MUST refuse to resolve a caller's row for
  such a runtime even when a stored manifest says otherwise.
- `service_token` (revision 12) is valid on the `rest` runtime only,
  because the platform itself makes the call that carries the token. It
  requires the block `serviceToken: {grant, ...}`, which no other kind may
  carry, and it MUST NOT carry `inject`, `oauth` or `agents`. The token
  always travels as `Authorization: Bearer`. `grant` is `secret`,
  `assertion` or `self_signed` (revision 17). `tokenUrl`, `clientId` and
  `scopes` belong to `secret` and `assertion`: both need `tokenUrl` and
  `clientId`. `tokenUrl` follows the rules of `baseUrl` (§9.1).
  Only its scheme, host and port are stored in the same canonical form,
  and its path is kept as written, a trailing slash included. That path
  holds only what `request.path` allows outside its places (§9.2):
  letters, digits, `-._~`, `!$&'()*+,;=`, `:`, `@`, `/`, and `%` followed
  by two hex digits. `clientId` holds 1 to 256 characters under the text
  rule of §9.5, without a line break or a tab.
  `scopes` holds at most 32 distinct entries, each 1 to 256 printable ASCII
  characters without a space, `"` or `\`. The token address comes from the
  manifest and never from the stored secret. `subject` and `audience` are
  refused with `grant: secret`, and `keyId`, `issuer` and `claims` with any
  grant but `self_signed`.
  - With `grant: secret` the platform runs the OAuth client credentials
    grant of RFC 6749 section 4.4 at `tokenUrl`. It authenticates the
    client with HTTP Basic from `clientId` and the stored secret, each
    encoded first with the `application/x-www-form-urlencoded` algorithm
    as RFC 6749 section 2.3.1 says (revision 14), and sends `scope` as the
    scopes joined by spaces. When `scopes` is empty it sends no `scope`
    parameter (revision 14).
  - With `grant: assertion` the platform runs the JWT bearer grant of RFC
    7523 section 2.1 at `tokenUrl`. The assertion is a JWT the platform
    signs with the stored private key using RS256. Its `iss` is `clientId`,
    its `aud` is `audience` when the manifest names one and `tokenUrl`
    otherwise, and its `sub` is `subject` when the manifest names one
    (revision 17). Its `scope` claim holds the scopes joined by
    spaces and is left out when `scopes` is empty (revision 14), and it
    carries `iat` and `exp`.
  - With `grant: self_signed` (revision 17) the platform asks nobody. It
    signs a JWT with the stored private key and sends that as the token. The
    block then holds `keyId`, `issuer`, `subject`, `audience` and `claims`,
    each optional, but `issuer` or `subject` MUST be there, and `tokenUrl`,
    `clientId` and `scopes` are refused.
    - `keyId` is the `kid` of the header, `issuer` the claim `iss`,
      `subject` the claim `sub` and `audience` the claim `aud`, written as
      one string. Each holds 1 to 256 characters under the text rule of
      §9.5, without a line break or a tab. An absent one leaves its member
      out.
    - `claims` holds at most 8 more claims, each a text of the same form. A
      name holds 1 to 128 printable ASCII characters without a space, `"`
      or `\`, and is none of `iss`, `sub`, `aud`, `iat`, `exp`, `nbf` and
      `jti`.
    - The key decides the algorithm: `ES256` for a P-256 key and `RS256` for
      an RSA key of 2048 bits or more. The platform MUST refuse to store any
      other value for such a server.
    - The reference platform dates `iat` 60 seconds back, so that a clock
      that runs a little fast does no harm, and sets `exp` 540 seconds after
      `iat`. The manifest cannot change that. It signs a new token before
      the old one ends and after a 401 of the API.
    - The stored key belongs to the server. A role MUST NOT have one of its
      own, because the manifest names one key id.

  `grant: secret` was fired against Keycloak 26.8.2 on 2026-12-12, which
  took the pair encoded as above and refused the raw pair: [live].
  `grant: assertion` was fired that day against a scratch token address
  that checks the claims and the signature. Against Google it was fired on a
  production server, as read on 2026-12-23: [live].
- `agents` (`own` default, `sponsor`, `shared`; caller kinds only, revision
  4) says what an agent with no row of its own runs on: nothing (`own`), its
  sponsor's own row when the sponsor allowed agents on it (`sponsor`), or
  the server's shared static rows (`shared`). A human caller never falls
  back; an own row that exists but is expired or unusable MUST deny rather
  than fall through. The gateway's audit record names the source it used.
- `agents: client_credentials` (kind `oauth` only, revision 5) gives each
  agent a token of its own client at the server's provider. The platform
  runs the OAuth client credentials grant (RFC 6749 section 4.4) there and
  authenticates with a client assertion it signs (RFC 7523 section 2.2, `iss`
  and `sub` the client id). The client id MUST be the username of the
  verified calling session and MUST NOT come from the manifest, the request,
  a header or a tool argument, because whoever chooses it chooses the
  identity the upstream sees. The token stays gateway-side like every other
  credential. A human caller never gets such a token, and an agent's own
  stored sign-in wins over it.
- On a provider whose operator configuration names a Microsoft Entra agent
  identity blueprint (revision 10), the platform gets that token in the two
  grants of the Entra agent identity exchange. The blueprint authenticates
  with a certificate assertion the platform signs and asks for an exchange
  token for the agent's Entra agent identity, which then presents it and
  gets its own token. The client id is then the Entra agent identity the
  platform holds on the verified calling agent's own record, written by the
  identity source or an administrator. It MUST NOT come from the manifest,
  the request, a header or a tool argument either. An agent whose record
  holds none MUST be refused before the identity provider is asked, and the
  exchange token MUST NOT be kept, logged or returned.
- `inject` is required for `static`, `oauth` and `token`, and forbidden for
  `none` and `service_token`.
- `inject.as: header` is only valid for `remote` and `rest` runtimes;
  `inject.as: env` only for `command` and `oci` runtimes (stdio has no
  headers; remotes get no process environment, and on `rest` the platform
  makes the request itself and starts no process).
- On the `rest` runtime, the name under `inject.name` is an HTTP token of 1
  to 64 characters, because the platform sends the secret in the header of
  that name. It is none of the names that frame the request, without
  regard to case: `host`, `content-length`, `content-type`,
  `transfer-encoding`, `connection`, `upgrade`, `te`, `trailer` and the
  three method override names of §9.1, because only the platform sets
  them.
- `inject.template` MUST contain `{{secret}}` (default `"{{secret}}"`). The
  rendered value exists only gateway-/runtime-side. No API surface may return
  it to a client; conformance includes a never-leaks test.
- A `static`, `oauth`, `token` or `service_token` app with no resolvable
  secret for the calling session MUST deny the call (fail closed) rather
  than call upstream uncredentialed.

## 4. Exposure and limits

`straza.exposure.tools` (glob list, default `["*"]`) is the manager-level cap:
tools not matched simply do not exist in any catalog. Role `tool_bindings`
narrow further; a session sees the intersection.

`straza.exposure.views` (boolean, default false, revision 6) lets the server
show its MCP Apps views (extension `io.modelcontextprotocol/ui`). A view is a
`ui://` resource whose content is one HTML document of type
`text/html;profile=mcp-app`, linked from a tool by `_meta.ui.resourceUri` or
by the older flat key `_meta["ui/resourceUri"]`. When the key is true:

- The platform's own `initialize` to the server MUST advertise the extension
  with that media type, and a change of the key MUST take effect on a new
  upstream session.
- The platform reads each view an exposed tool links and serves it only on
  the server's own gateway endpoint, to a caller whose catalog holds a tool
  that links it. A view that cannot be read, is not a `ui://` resource, is
  not exactly one text item of that media type, or exceeds 2 MiB is not
  served, and the tools that link it are listed without that link. A server
  may have at most 32 views served.
- A change of a served view or of a tool's link counts as a change of the
  server's tool inventory.

When the key is false or absent, the platform's `initialize` is unchanged,
no view is served, and no listed tool carries `_meta.ui` or the flat key.
A manifest on the `rest` runtime MUST NOT set the key to true (revision
12), because a REST API serves no MCP Apps views.
Changing the key is a decision about what a server may put in front of
people, so a platform SHOULD reserve it to the same standing as a change of
the runtime.

`straza.limits` (`cpu` and `mem` as Kubernetes quantities; `rps`;
`timeoutSeconds`) are always parsed and persisted; `rps` and
`timeoutSeconds` are enforced, and `cpu` and `mem` are recorded and not yet
enforced. `rps` bounds `tools/call` at the gateway in two counts. One
session may make `rps` calls a second to this app. All sessions of one user
together may make five times as many calls to this app as one session may,
in rate and in burst, so opening more sessions gives a user no more calls.
The burst of one session is `rps` calls and at least one. A call past
either count is refused before the policy decision and before the upstream
call, and the refusal leaves one deny record. An app on the `remote` or
`rest` runtime whose `rps` is absent or `0` gets 20. On every other runtime
an absent or `0` `rps` means no limit.
`timeoutSeconds` caps a single gateway→upstream `tools/call` for this app;
`0`/absent means the server-wide `apps.upstreamTimeout` (default 30 s)
applies. Both MUST be >= 0.

## 5. Registry import

`strazactl apps import` converts one MCP-registry `server.json` object into a
manifest. Rules (deterministic; fixtures in `spec/conformance/registry/`):

1. `server:` = the input, verbatim.
2. `metadata.namespace` = the part of the registry `name` before the last
   `/`; `metadata.name` = the part after it, lowercased, with every character
   outside `[a-z0-9-]` replaced by `-` and leading/trailing `-` trimmed
   (overridable with `--name`).
3. Runtime selection precedence: first `remotes[]` entry with
   `type: streamable-http` → `remote`; else first `packages[]` entry with
   `transport.type: stdio` in registry-type order `oci`, `npm`, `pypi` →
   that runtime. Anything else (e.g. SSE-only remotes) MUST be rejected.
   `--runtime` overrides the precedence among available options.
   - `npm` → `command`: `exec: npx`, `args: [-y, <identifier>@<version>]`.
   - `pypi` → `command`: `exec: uvx`, `args: [<identifier>==<version>]`.
   - `oci` → `oci`: `image: <identifier>` (docker `runtimeArguments` are NOT
     translated, because the platform sandboxes containers itself).
4. Non-secret `environmentVariables` with a fixed `value` → runtime `env`
   entries.
5. Exactly one `isSecret: true` variable or header is supported in v1beta1
   (more → reject): it becomes `credential: {kind: static}` with
   `inject.as: env` (packages) or `inject.as: header` (remotes),
   `inject.name` = the variable/header name, and `inject.template` = the
   registry `value` with its `{placeholder}` replaced by `{{secret}}`
   (no value → `"{{secret}}"`).
6. `exposure`, `limits`: defaults.

## 6. Versioning

`straza.dev/app-manifest/v1beta1`. Changes to this artifact follow the
additive-change rule in the spec README: schema + fixtures + CHANGELOG +
version bump in the same PR.

New manifests MUST declare `apiVersion: straza.dev/v1beta1`. The
pre-release ids are a clean break (2026-07-21, the brand rename) and are
NOT accepted, with no deprecated grace.

## 7. Objects

`straza.objects` (revision 7) says which object type a server's tools act
on, which tool lists the objects, and how each tool reaches them. A server
has at most one object type. The block is the pinned declaration: a platform
decides with this copy only, never with the server's live marks.

```yaml
straza:
  objects:
    type: repo
    plural: repos
    list:
      tool: repo_list
      attributes:
        - {name: team, setBy: org}
        - {name: topic, setBy: object}
    tools:
      pr_create: {argument: repo}
      search_code: all
      get_me: none
```

- `type` (required) is one lowercase word of up to 32 letters, digits or
  hyphens that starts with a letter (`^[a-z][a-z0-9-]{0,31}$`).
- `plural` is the word people read for many objects, up to 40 characters of
  the same form. Absent means the type plus `s`.
- `list.tool` (required) names the server's listing tool. A tool name here
  and in `tools` follows the MCP specification: 1 to 128 ASCII letters,
  digits, underscores, hyphens or dots.
- `list.attributes` names at most 16 attributes the listing returns and the
  platform keeps. Each has a `name` (`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`,
  unique in the list) and `setBy`, who can set the value in the source
  system: `org` means only the organization's admins, `object` means the
  object's own admins as well. Absent `setBy` reads as `object`.
- `tools` maps a tool name to its reach, one of four:
  - `{argument: <name>}`: the call names one object in that argument. The
    argument MUST be a top-level property of the tool's `inputSchema`, of
    type string, listed in `required`. Its name matches
    `^[A-Za-z_][A-Za-z0-9_-]{0,63}$`.
  - `credential`: the call does not name the object, and the credential the
    call carries limits what it reaches.
  - `all`: the tool can reach every object, such as a search across them.
  - `none`: the tool touches no object, such as a tool that answers who the
    caller is.

  A tool the mapping does not name reaches every object, as `all` does,
  until a person decides. So a tool the server adds later never slips past a
  limit. The listing tool lists every object by nature, so it reads as
  `all` with no decision to make, and a block MUST NOT name it with another
  reach (revision 8).

A platform MUST NOT publish a block whose listing tool the running server
lacks or does not mark `readOnlyHint: true`, whose `argument` breaks the
rule above against the live `inputSchema`, or whose reach for a tool is
looser than the server's own mark. A change of this block alone SHOULD NOT
restart the server's instances.

### 7.1 Tool marks

A server that adopts the convention marks its tools in its `tools/list`
answer with `_meta` keys under the prefix `ai.straza/`, as the MCP
specification asks of third-party extensions:

```json
{ "name": "pr_create",
  "_meta": { "ai.straza/object": { "type": "repo", "argument": "repo" } } }
{ "name": "search_code",
  "_meta": { "ai.straza/object": { "type": "repo", "reach": "all" } } }
{ "name": "repo_list", "annotations": { "readOnlyHint": true },
  "_meta": { "ai.straza/lists-objects": { "type": "repo",
    "attributes": [ { "name": "team", "setBy": "org" } ] } } }
```

`ai.straza/object` carries a `type` and either an `argument` or a `reach`
(`all`, `none` or `credential`), never both. `ai.straza/lists-objects` sits
on exactly one tool. Every mark of a server names the same type. The tool
that carries `ai.straza/lists-objects` carries no `ai.straza/object` mark,
or one with the reach `all`, and it counts as marked `all` (revision 8).

Marks only pre-fill a draft of this block. A person publishes the pinned
copy. A pinned reach MAY be stricter than the server's mark, where `all` is
stricter than every other reach and every reach is stricter than `none`,
and MUST NOT be looser. The `ai.straza/*` keys count toward the server's
tool inventory, so a changed mark is drift that a person resolves with a
new draft.

### 7.2 The listing

The platform calls the listing tool with an ordinary `tools/call`, with the
arguments `{}` for the first page and `{"cursor": "<nextCursor>"}` for each
page after. The tool answers in `structuredContent`:

```json
{ "objects": [ { "value": "Strazahq/straza", "id": "9012331", "title": "straza",
                 "attributes": { "team": "product" } } ],
  "nextCursor": "4" }
```

- `value` is the canonical string a tool argument carries, a non-empty
  string of valid UTF-8 that names one object in the listing.
- `id` never changes and is never reused. It is a JSON string or an integer
  number, which the platform keeps as its decimal string, and names one
  object in the listing. An item with no `id` uses its value as the id.
- `title` is the name people read.
- `attributes` maps a name to a string or a list of strings. The platform
  keeps only the attributes `list.attributes` names.
- `nextCursor` absent or empty ends the listing.

A listing counts only when every page arrived. A result with `isError: true`
is a failure. Limits: at most 100,000 objects per server, 512 bytes per
value and per id, 256 bytes per title, and 16 attributes per object, each a
string of at most 128 bytes or a list of at most 16 such strings. A page may
take 30 seconds and a whole listing 5 minutes. A listing over a limit,
with a conflict, or that fails in any other way changes nothing: the
platform keeps the last good list.

An item that repeats an earlier item of the same listing exactly, with the
same value, id, title and kept attributes, is dropped, because a server
that pages by page number shifts its items when an object is created while
the platform lists. A conflict fails the listing as a whole: one value with
two ids, one id with two values, or one value or id seen twice with a
different title or attributes.

### 7.3 The listing credential

- On a `remote` runtime whose credential kind is `static`, `oauth` or
  `token`, the listing call carries the server's listing credential, a
  secret stored for that purpose and nothing else. The platform MUST NOT
  fall back to the server's own secret, a role's or a caller's, and MUST
  NOT send the listing credential on any other tool call. Without one, the
  listing fails.
- On a `remote` runtime with credential kind `none`, the listing call
  carries no credential.
- On a `command` or `oci` runtime, the server is one process with one
  identity, so the listing goes to that process with no per-call
  credential.

### 7.4 What a declaration promises

Every declaration, whether the server's marks or a person wrote it, carries
three promises that the platform cannot check:

1. The call touches only the object the argument names.
2. The value names exactly one object at the time of the call, with no
   rename redirect, alias or case folding.
3. The server accepts calls only from the gateway, or verifies a credential
   only the gateway can obtain.

### 7.5 Later revisions

`source: admin` and `fields`, which let a person declare objects for a
server that marks nothing and say where each item's value, id, title and
attributes sit, come in a later revision. A platform of this revision
refuses them as unknown keys.

## 8. Git

`straza.git` (revision 9) lets an agent run plain git against a git host
through Straza. The agent's git reaches `straza service`, which asks the
platform for a git grant: a short token that lets the resource server at
`url` serve one fetch or one push of one repo (spec/grant). The platform
decides each grant as a call of the tool that `ops` maps the operation to,
with every gate a `tools/call` of that tool passes. The resource server
holds the git host's credential, so the block names none.

```yaml
straza:
  objects:
    type: repo
    list:
      tool: repo_list
    tools:
      git_fetch: {argument: repo}
      git_push: {argument: repo}
  git:
    url: https://ghapp.example.com
    upstream: https://github.com
    ops:
      fetch: git_fetch
      push: git_push
```

- `url` (required) is the resource server's public base URL. Its canonical
  form is the `aud` of every git grant for this server, and the resource
  server serves git under `<url>/git/<owner>/<name>.git/`. A resource
  server compares `aud` with its own public URL byte for byte, so the two
  MUST name the same canonical URL.
- `upstream` (required) is the base URL of the git host the server's repos
  live on, such as `https://github.com`. The platform takes a repo URL as
  this server's when `upstream` followed by `/` prefixes it. It reads the
  owner and name from the next two path segments with `.git` removed, and
  looks the repo up in the server's object list without regard to case.
  The platform tells clients every upstream, so that git sends only those
  hosts through Straza.
- Both URLs are absolute and use `https`, or `http` on a loopback host only:
  `localhost`, `::1` or an IPv4 address in 127.0.0.0/8. They carry no
  userinfo, query or fragment. A platform MUST refuse any other URL. It
  MUST store each in canonical form: the scheme and host in lower case, no
  port when it is the scheme's default (443 for https, 80 for http), and no
  trailing slash. The path keeps its case.
- `ops` (required) maps `fetch`, `push` or both to tool names of the
  server, which follow the tool name rule of §7. At least one op is mapped.
  A fetch grant is decided as a call of the fetch tool, and a push grant as
  a call of the push tool. The platform gives no git grant for an op the
  block does not map.
- The block MUST NOT appear without `objects` (§7), and each mapped tool
  MUST be pinned under `objects.tools` with the reach `{argument: <name>}`.
  A git grant names exactly one repo, and the platform passes it to the
  decision in the argument the pin names. So the object gate checks that
  repo, and an approval's fingerprint and card show it. A tool with another
  reach names no argument to pass the repo in.

## 9. REST

`straza.runtime.rest` (revision 12) describes an HTTP API that the platform
calls itself. Each tool of the block is one MCP tool of the server, and each
call of it is one HTTP request below the base URL, made with the server's
credential, so an agent never holds that credential. A tool that sends a
file to an address the API handed out is the one exception (§9.8): its
request goes to that address, and without the credential.

```yaml
straza:
  runtime:
    kind: rest
    rest:
      baseUrl: https://api.github.com
      tools:
        - name: repos_get-content
          access: read
          description: Gets the contents of a file or directory in a repository.
          request: {method: GET, path: '/repos/{owner}/{repo}/contents/{path}'}
          params:
            owner: {in: path, type: string, required: true}
            repo: {in: path, type: string, required: true}
            path: {in: path, type: string, slashes: true, required: true}
            ref: {in: query, type: string, description: The name of the commit/branch/tag.}
          responseHeaders: [Link]
  credential:
    kind: static
    inject: {as: header, name: Authorization, template: "Bearer {{secret}}"}
```

A platform MUST refuse a manifest that breaks a rule of this section. It
MAY report only the first ten problems of the `rest` block, followed by the
number of the others. A `rest` document holds at most 524,288 bytes as it
was handed in. On the `rest` runtime, `credential.inject.as` MUST be
`header`, `exposure.views` MUST NOT be true, and the `objects` and `git`
blocks MUST NOT appear.

### 9.1 The block

- `baseUrl` (required) is an absolute URL of at most 2,048 characters with
  the scheme `https`, or `http` on a loopback host only: `localhost`, `::1`
  or an IPv4 address in 127.0.0.0/8. It carries no user name, query or
  fragment. A host that holds a `%` is refused, because no host name holds
  one. A platform MUST store it in the canonical form of §8: the scheme
  and host in lower case, no default port and no trailing slash, with the
  path's case kept.
- `headers` holds at most 16 headers that every request carries, each a
  `name` and a `value`. A name is an HTTP token of 1 to 64 characters,
  unique without regard to case. A value holds 1 to 1,024 characters of
  printable ASCII, space and tab included. These names are refused without
  regard to case, because they carry a credential or frame the request:
  `authorization`, `proxy-authorization`, `cookie`, `host`,
  `content-length`, `content-type`, `transfer-encoding`, `connection`,
  `upgrade`, `te` and `trailer`. The method override headers
  `x-http-method-override`, `x-http-method` and `x-method-override` are
  refused too, because an API that honors one runs the request under
  another method: a fixed one turns every read into a delete, and one an
  agent may set does the same for a single call. When the credential is
  injected as a header, its `inject.name` is refused as well.
- `tools` (required) holds 1 to 200 tools with distinct names.

### 9.2 A tool

- `name` (required) matches `^[A-Za-z0-9_.-]{1,61}$`. The length of
  `metadata.name`, plus two for the `__` separator, plus the length of the
  tool name is at most 64, because clients cut longer names.
- `description` (required) holds 1 to 1,024 characters, counted as Unicode
  code points, under the text rule of §9.5.
- `access` (required) says what the request does: `read` changes nothing,
  `write` changes data, and `destructive` deletes or cannot be undone.
  `read` is allowed with GET and POST only, because POST is also used for
  searches and the other methods change data. The platform announces
  `read` as the tool's read-only hint and `destructive` as its destructive
  hint. Policy does not read `access`.
- `request` (required) holds the `method`, the `path` or the `address`
  (§9.8), and the `encoding`.
  - `method` is `GET`, `POST`, `PUT`, `PATCH` or `DELETE`, in upper case.
  - `path` holds 1 to 1,024 characters and starts with `/`. Outside its
    places it holds only the characters RFC 3986 allows in a path: letters,
    digits, `-._~`, `!$&'()*+,;=`, `:`, `@`, `/`, and `%` followed by two
    hex digits. A place is `{argument}`, where the argument is a key of
    `params` with `in: path`, and every path parameter has a place in the
    path at least once. A place may share a segment with literal text and
    with other places. A literal segment that is `.` or `..` after
    percent-decoding, such as `..` or `%2e%2e`, is refused, and so is an
    empty segment, except that one trailing slash is kept. A segment that
    holds a place holds no `%2e` or `%2E`, because an argument could turn
    it into `.` or `..`.
  - `encoding` is `json`, `form`, `form_brackets`, `multipart`, `raw` or
    `related`, and appears only with a body. A tool with a body and no
    encoding uses `json`, and the platform stores it so. `json` sends the
    body as JSON. `form` sends each top-level property as one form field,
    and a list as one field for each entry under the same name.
    `form_brackets` sends a member of an object as `a[b]=v` and an entry of
    a list as `a[0]=v`, to any depth. `multipart`, `raw` and `related`
    (revision 16) send a file (§9.7).
- `params` holds the tool's arguments (§9.3).
- `body` is the JSON Schema of the request body (§9.4).
- `responseHeaders` holds at most 8 HTTP tokens of 1 to 64 characters,
  unique without regard to case, that the platform passes back with the
  answer. `set-cookie` and `set-cookie2` are refused without regard to
  case.
- `maxResponseBytes` is the answer limit of the tool, from 1,024 to
  16,777,216 bytes. An absent limit reads as 1 MiB.

A platform MUST encode a path argument so that only letters, digits and
`-._~` stay as they are. Microsoft Graph puts places inside quotes, as in
`getByName(name='{name}')`, so a quote in an argument must not end the
literal. Before it sends a request, the platform MUST refuse a call in
which a path segment that holds a place is empty, `.` or `..` after
percent-decoding, once the arguments are filled in.

### 9.3 Parameters

`params` maps an argument name to a parameter. It holds at most 64
parameters. A key matches `^[A-Za-z_][A-Za-z0-9_-]{0,63}$`, and the key
`body` is refused, because the body is the argument of that name. A key is
read as its text, so a parameter named `on`, `yes` or `null` keeps that
name.

- `in` (required) is `path`, `query` or `header`.
- `name` is the name on the wire when it differs from the key. It is
  allowed in the query and in a header. In the query it holds 1 to 128
  characters of printable ASCII without space, `&`, `=` and `#`. In a header
  it is an HTTP token of 1 to 64 characters and none of the names §9.1
  refuses. A header parameter's effective name, the key when `name` is
  absent, follows the same header rule. Two parameters of one tool with
  the same `in` and the same effective name are refused, without regard to
  case in a header. A query parameter whose effective name is `_method` is
  refused, because some web frameworks read it as the request's real
  method, so the tool would run under another method than the one a person
  reviewed.
- `type` (required) is `string`, `integer`, `number` or `boolean`.
- `list` is `repeat` or `comma`, in the query only. It makes the parameter
  a list of its type. `repeat` writes the name once for each entry, and
  `comma` writes the entries joined by commas.
- `slashes: true` is allowed on a path parameter of type string without
  `list`, whose place is a whole path segment. The value may then hold
  slashes. The platform encodes each part between slashes on its own and
  refuses a part that is empty, `.` or `..`.
- A path parameter without `fixed` MUST say `required: true`.
- `description` is optional and holds at most 512 characters under the
  text rule.
- `enum` holds one or more values of the parameter's type. A string value
  holds at most 256 characters under the text rule, without a line break or
  a tab.
- `fixed` is one value of the parameter's type, or with `list` a list of
  one or more such values. The platform sends it on every call, and the
  parameter leaves the tool's input, so `required` and `enum` are refused
  beside it. A fixed string holds at most 1,024 characters under the text
  rule, without a line break or a tab. `fixed` written with no value or
  with null is refused, because the parameter would then not be fixed and
  an agent could set it.

These rules hold for every value of `fixed` and `enum`:

- A whole number lies between -9,007,199,254,740,991 and
  9,007,199,254,740,991, because JSON does not carry a larger one exactly
  and the stored document would hold another number. This holds in either
  spelling, so `9007199254740993.0`, which YAML rounds before the parser
  sees it, is refused too.
- A value that YAML reads as a date, such as an unquoted `2022-11-28`, is
  refused, because it would be stored in another form. Quoted, it is a
  string.
- A path parameter's value is not empty, `.` or `..`, and with `slashes`
  no part between its slashes is. A segment of the path whose places are
  all filled by fixed values does not become `.` or `..`, with each
  `%2e` of its literal text read as a dot.
- A header parameter's value holds only printable ASCII, a space and a
  tab.

Before it sends a request, the platform MUST refuse a call whose argument
is not of the parameter's type, is not one of its `enum` values, or names a
parameter that carries `fixed`.

### 9.4 The body

`body` is allowed with `POST`, `PUT`, `PATCH` and `DELETE`. It is a JSON
Schema whose top `type` is `object` or `array`, and with the encoding `raw`
`string` (§9.7). With `form` and
`form_brackets` the top type is `object`. With `form`, every top-level
property is a scalar, whose `type` names only `string`, `integer`,
`number`, `boolean` or `null`, or a list of scalars, whose `type` is
`array`, alone or with `null`, and whose `items` is a scalar. Its
`additionalProperties` is then a boolean or a scalar.

A body schema holds only these keywords: `type`, `title`, `description`,
`properties`, `required`, `additionalProperties`, `items`, `enum`, `const`,
`default`, `format`, `minimum`, `maximum`, `exclusiveMinimum`,
`exclusiveMaximum`, `multipleOf`, `minLength`, `maxLength`, `minItems`,
`maxItems`, `minProperties`, `maxProperties`, `uniqueItems` and
`x-straza-file` (§9.7). Any other keyword is refused, with the tool and the
place in the body named.
Composition, references and `pattern` are the common ones.

- `type` is one name or a list of distinct names out of `object`, `array`,
  `string`, `integer`, `number`, `boolean` and `null`.
- `properties` maps a property name of 1 to 128 characters to a schema.
  `additionalProperties` is a boolean or a schema. `items` is one schema.
- `required` is a list of strings. `enum` is a list with at least one
  value.
- `minimum`, `maximum`, `exclusiveMinimum` and `exclusiveMaximum` are
  numbers, and `multipleOf` is a number above 0. `minLength`, `maxLength`,
  `minItems`, `maxItems`, `minProperties` and `maxProperties` are whole
  numbers of 0 or more. `uniqueItems` is a boolean, and `format` is a
  string.
- `description` holds at most 1,024 characters and `title` at most 256,
  both under the text rule.
- Every property name, every entry of `required`, `format`, and every
  string under `enum`, `const` and `default`, the keys of an object there
  included, follow the text rule without a line break or a tab. A string
  under `enum`, `const` or `default` holds at most 1,024 characters,
  `format` at most 64 and an entry of `required` at most 128.
- Every number the body holds, under a keyword or inside a value of
  `enum`, `const` or `default`, is refused when it is a whole number below
  -9,007,199,254,740,991 or above 9,007,199,254,740,991, in either
  spelling, because JSON does not carry a larger one exactly.
- A top-level property named `_method` is refused with any encoding,
  because some web frameworks read it as the request's real method, so the
  tool would run under another method than the one a person reviewed. A
  schema that does not set `additionalProperties` to false lets a caller
  add properties, so before it sends a request the platform MUST also
  refuse a call whose body holds a top-level property of that name
  (revision 13). With the encodings `form`, `form_brackets` and `multipart`
  it MUST refuse as well a top-level property whose name reads as `_method`
  the way PHP reads a form name: the name ends at its first NUL character, its
  leading spaces are dropped, and then each space, each `.` and each `[`
  is read as `_`.
- A value under `enum`, `const` or `default` that YAML reads as a date is
  refused, because it would be stored in another form.
- The depth is at most 10. The body counts as 1, and each step into a value
  of `properties`, into `items` or into a schema under
  `additionalProperties` adds one.
- A mapping key in the body that is not a string is refused, because JSON
  cannot carry it.

### 9.5 The text rule

A description, a title, a client id, a string of `enum` and `fixed`, and
the strings of a body that §9.4 names are valid UTF-8. They hold no
control character other than a line break and a tab, no format character
such as a zero-width space or a bidirectional mark, no line or paragraph
separator, no private use character, no variation selector and no other
default ignorable code point: no character of the Unicode categories Cc,
Cf, Zl, Zp and Co or of the properties Variation_Selector and
Other_Default_Ignorable_Code_Point. A reviewer cannot see such characters,
and they are how hidden instructions travel. The schema states the
categories with Unicode property escapes in its patterns. Its patterns
cannot name the two properties, so it states them as explicit ranges, as
of Unicode 15.0: U+034F, U+115F to U+1160, U+17B4 to U+17B5, U+180B to
U+180F, U+2065, U+3164, U+FE00 to U+FE0F, U+FFA0, U+FFF0 to U+FFF8 and
U+E0000 to U+E0FFF. These ranges also hold a few characters of Cf.

### 9.6 The call

Revision 13. A platform that runs the `rest` kind makes one HTTP request
for each call, after the checks of §9.2 to §9.4.

- It builds the request from the arguments it checked and from nothing
  else, so a key the arguments hold twice cannot differ between the check
  and the request.
- It SHOULD refuse a path argument that holds a backslash, as the
  reference platform does, because some servers read a backslash in a path
  as a slash, so an argument of `..\..` would reach another path.
- It MUST NOT follow a redirect, because the hop would carry the credential
  of the call, the server's or a caller's, to an address no person reviewed.
- It MUST NOT send the request of a tool whose `access` is not `read` a
  second time, whatever its HTTP client would do on its own. A client
  library may send a request again when a reused connection fails, for a
  GET and for a request that carries an idempotency key, and over HTTP/2
  when the peer resets the stream. The reference platform therefore speaks
  HTTP/1.1 to the API and sends such a request on a connection of its own.
  The request of a `read` tool MAY be sent again when a reused connection
  failed before an answer came, as HTTP clients do for a request that
  changes nothing.
- It sets the header of `credential.inject` last, so no fixed header and no
  argument overrides the credential.
- It MAY bound the request it builds. The reference platform refuses a
  call whose URL and body together would pass 8 MiB, because a form body
  repeats a field's name for each entry of a list.
- It hands on an answer whose body is text, up to the tool's
  `maxResponseBytes`, counted after the body is unpacked, together with the
  headers `responseHeaders` names. It MUST NOT cut a longer answer and
  hand on the part, because cut JSON misleads. It refuses the answer and
  says to ask for less.
- A body is text when it is valid UTF-8, or, since revision 19, when it
  starts with a UTF-16 byte order mark and at least one character of
  well-formed UTF-16 without a NUL follows. The platform hands on UTF-16 as
  UTF-8 without the mark, and `maxResponseBytes` bounds both the bytes
  received and that UTF-8. Only the mark decides, so a `charset` in
  `Content-Type` changes nothing.
- An answer with a status that is not 2xx is the API's answer to the call,
  and the platform does not send the call again. The reference platform
  hands the status and, on a 4xx or 5xx answer, the body's text to the
  caller as a failed tool result. Two answers are exceptions, which it answers with an error of
  its own and without the body: a 401 to a request that carried a
  credential, the server's or a caller's, and a 429. The events specification, revision 87,
  says how each answer ends in the audit record.

### 9.7 A file

Revision 16. The keyword `x-straza-file` marks a string of a body as a file.
The agent gives the path of a file on its machine in that place, and the
platform sends the file's bytes in the place of the string. spec/file-send
says how the file gets from the agent's machine to the platform, and its
section 3.3 says how both read a file's type from its first bytes.

```yaml
request: {method: POST, path: '/upload/{package}/bundles', encoding: raw}
body:
  type: string
  description: The app bundle.
  x-straza-file:
    types: [application/zip]
    maxBytes: 200000000
    sendAs: application/octet-stream
```

- `types` (required) lists 1 to 32 types the file may have, so that a person
  who reviews the manifest can read them all. An entry is a type in lower
  case without parameters, such as `application/pdf`, a wildcard for one
  kind, such as `image/*`, or `*/*` for a file of every type.
  `application/octet-stream` is refused, because every file would fit it.
- `maxBytes` (required) is the largest file in bytes, from 1 to
  5,368,709,120.
- `as` is the spelling of the file as text, with the encoding `json` only:
  `base64` with padding, `base64url` without padding, or `dataUrl`, which is
  `data:<type>;base64,` followed by the base64 text. An absent `as` reads as
  `base64`.
- `sendAs` is the type the API is told in place of the file's own, for an API
  that takes one type for every file. It does not change what `types` lets
  through.

The keyword stands on a schema whose `type` is `string` and that holds no
other keyword but `title` and `description`, because the agent gives a path
there and not the text that the API gets. It stands below `properties` or
`items`, or on the body itself with the encoding `raw`. It stands nowhere
below `additionalProperties`, because the document would not name the
argument.

The encoding says where the file goes:

| `encoding` | The body schema | The request |
|---|---|---|
| `json` | Marked strings at any depth and in lists. | The file as text in the place of the string. |
| `multipart` | An object. Each property is a scalar or a marked string, and `additionalProperties` is a boolean or a scalar. | `multipart/form-data`. Each property is one field under its name, and a marked one is the file, with its name and its type. |
| `raw` | One marked string. | The file is the whole body, and `Content-Type` is its type. |
| `related` | An object with exactly two properties, one of type `object` with no mark in it and one marked string. `additionalProperties` is absent or false. | `multipart/related`. The object comes first as `application/json`, then the file with its type. |

A scalar is the one of §9.4. The type the API is told is `sendAs` when the
mark holds one, and the file's own otherwise.

- A tool with a mark is not `read`, and its method is `POST`, `PUT` or
  `PATCH`. The encodings `form` and `form_brackets` carry no mark.
- With `raw` and `related` a call always needs its file, whatever `required`
  says. With `json` and `multipart` the schema's `required` says it.
- A call holds at most 10 files.
- The platform MUST refuse a call in which a marked string holds anything but
  the file object of spec/file-send, and it MUST do so before it asks a
  person to approve the call.
- The platform MUST NOT send the bytes of a file that does not fit `types`,
  is larger than `maxBytes` or differs from its file object as a whole
  request. It breaks the request off instead.
- The bytes of a file do not count against the bound of §9.6 on the request.

In the tool that a platform announces, the marked string keeps the keyword,
so that the program on the agent's machine finds it. The reference platform
adds these sentences to the string's own description: "Give the path of a
file in the folder you work in. Straza sends the file itself. Allowed:
<types>, at most <size>."

### 9.8 An address the API hands out

Revision 18. Some APIs take a file in three steps: a request reserves the
upload and its answer holds an address, the bytes go to that address, and a
last request says that the upload is done. The first and the last step are
tools like any other. For the step between them `request` names `address` in
place of `path`:

```yaml
- name: upload_send
  access: write
  description: Sends the file to the address that a reserve tool answered.
  request:
    method: PUT
    encoding: raw
    address:
      hosts: ['*.blobstore.apple.com']
      from:
        asset_image_reserve: data.attributes.uploadOperations[].url
        review_attachment_reserve: data.attributes.uploadOperations[].url
  body: {type: string, description: The file., x-straza-file: {types: [image/png, application/pdf], maxBytes: 20000000}}
```

- The tool takes one more argument, the required string `address`. The agent
  passes the address on from the answer of another tool.
- `hosts` (required) lists 1 to 8 hosts, each a host name in lower case with
  two or more labels, or `*.` in front of one for every host below it. The
  last label holds a letter. A host MUST NOT cover the host of `baseUrl`: a
  request to the API itself needs a path, so that a person sees which one it
  is.
- `from` (required) holds 1 to 16 members. The name of each is a tool of this
  manifest with a `path`, and its value is the place of the address in the
  JSON answer of that tool: the names from the outside in, with dots between
  them and `[]` after a list, such as `data.items[].url`. A place holds 1 to
  256 bytes and at most 10 names, and `[]` stands alone in front when the
  answer itself is a list. Such a tool has a `maxResponseBytes` of at most
  1,048,576.
- `method` is `PUT` or `POST`, `encoding` is `raw` or `multipart`, and the
  body marks a file (§9.7). Parameters stand in a header only. A parameter
  named `address` is refused.
- The platform MUST refuse an address that is not `https`, that carries a
  user or a port other than 443, that is longer than 8,192 bytes or whose
  host is not one of `hosts`.
- The platform MUST refuse an address that no tool in a `from` of this
  manifest answered to a call of the same caller through this platform,
  because a storage host often serves every customer of its vendor, and
  anybody can make an upload address there. The reference platform marks an
  address when it hands on the answer: it appends a fragment, `#straza-` and
  22 characters, which only the platform can compute, and it changes nothing
  else in the answer. The mark stands for this server, this caller and this
  address. It marks at most 100 addresses of one answer. An HTTP client does
  not send a fragment, so the address still works for one.
- It MUST make these checks before it asks a person to approve the call.
- The platform MUST send the path and the query of the address byte for
  byte, because a signature covers them. It MUST NOT follow a redirect.
- The request MUST NOT carry the server's credential, a caller's credential
  or a header of `headers`.
- The query of such an address lets its holder write one object at the
  vendor, so the platform leaves it out of the records of the call and of
  what an approver reads of it. An approval still counts for that one
  address. An address that a caller copies into another argument, or into a
  call of another tool, stays there as it is, because a platform that hides
  it there would let a caller hide any text behind such an address.
- The reference platform adds the MD5 and the SHA-256 of each file to the
  answer, both in hex, because the last step of some APIs asks for one.

Everything else of §9.6 and §9.7 holds: one call is one request, the file's
type, size and SHA-256 are checked while it passes, and the API never gets
the end of a file that does not fit.
