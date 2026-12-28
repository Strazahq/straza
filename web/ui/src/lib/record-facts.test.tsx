import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { type Fact, factGroup, recordDetail, recordFacts } from "./record-facts";

// The facts the record sheet shows of each kind of record, read from the
// shapes strazad writes on the chain.

const USER_ID = "0198b2c1-77aa-7f00-8e12-3c4d5e6f7a80";
const ACTOR_ID = "0198b2c1-9999-7f00-8e12-3c4d5e6f7a80";
const OWNER_ID = "0198b2c1-4444-7f00-8e12-3c4d5e6f7a80";
const ROW = "019a54d2-7e31-7c40-8d11-2a3b4c5d6f01";
const SNAP = "b642f38225f65fa84468a1c5e6ce0e533afcb80f8a1dc840a594f90b009ad6fc";

// ce is a CloudEvent as parseCE answers it.
const ce = (type: string, data: Record<string, unknown>) => ({ type, time: "2026-11-29T10:00:00Z", data });
// read is each fact as its label and its values.
const read = (facts: Fact[]) => facts.map((f): [string, string[]] => [f.label, f.values]);
const NOBODY = { about: "", username: "" };
// example is the data of a record as the event contract pins it.
const example = (name: string) => (JSON.parse(readFileSync(fileURLToPath(new URL("../../../../spec/events/examples/" + name + ".json", import.meta.url)), "utf8")) as { data: Record<string, unknown> }).data;
const NEW_DEVICE = "apd_019b4420-7c10-7d3a-9a51-3c5f1e2a7b01";
const ANSWERED: [string, string[]][] = [["User", ["judy"]], ["Name", ["Pixel 8"]], ["Via", ["approver-token"]], ["Fingerprint", ["sha256:772ed82b18ce9df4fced7b0dd770d8e5fc0c617a23144e25a132d65f6a2de5a7"]], ["Platform", ["android"]]];

const CALL = { session: "s-1", user: USER_ID, harness: "claude-code", event: "tool.pre", tool: "mcp.call", app: "ticketdesk", toolName: "close_ticket", effect: "allow", ruleId: "", setName: "", reason: "allowed by role access. No policy rule gates this tool.", snapshot: SNAP, granted: true, default: true };
const ADMIN = { actor: "dana", actorId: ACTOR_ID, actorVia: "session" };
const AGENTS = Array.from({ length: 22 }, (_, i) => "agent-" + (i + 1));
const listOf = (n: number) => ({ action: "transcripts.list", rows: 50, users: AGENTS.slice(0, n).map((a) => "id-of-" + a), usernames: AGENTS.slice(0, n) });

describe("recordFacts", () => {
  it.each([
    // A decision of a tool call or an MCP call.
    ["a call through a role on the shared row", "straza.audit.mcp", { ...CALL, bindingId: ROW, role: "ticket-agents", credentialId: "c-1", credentialSource: "shared" }, [["Role", ["ticket-agents"]], ["Credential", ["shared"]], ["Harness", ["claude-code"]]]],
    ["a call on the sponsor's row, with the owner", "straza.audit.mcp", { ...CALL, credentialId: "c-2", credentialSource: "sponsor", credentialOwner: OWNER_ID }, [["Credential", ["sponsor", OWNER_ID]], ["Harness", ["claude-code"]]]],
    ["a call on the caller's own row", "straza.audit.mcp", { ...CALL, credentialId: "c-3", credentialSource: "own" }, [["Credential", ["own"]], ["Harness", ["claude-code"]]]],
    ["a call on the agent's own client", "straza.audit.mcp", { ...CALL, credentialId: "client_credentials:a:b", credentialSource: "client_credentials" }, [["Credential", ["client credentials"]], ["Harness", ["claude-code"]]]],
    ["an object refusal with the roles it checked", "straza.audit.mcp", { ...CALL, effect: "deny", granted: false, rolesChecked: ["ticket-agents", "ticket-readers"] }, [["Roles checked", ["ticket-agents", "ticket-readers"]], ["Harness", ["claude-code"]]]],
    ["an object refusal that checked no role", "straza.audit.mcp", { ...CALL, effect: "deny", harness: "", rolesChecked: [] }, []],
    ["a hook call inside a subagent", "straza.audit.tool", { ...CALL, tool: "shell.exec", command: "make", agentType: "Explore", agentId: "ag-1" }, [["Harness", ["claude-code"]], ["Subagent", ["Explore"]]]],
    ["an issued git grant", "straza.audit.mcp", { ...CALL, event: "grant", grant: { jti: "j-1", op: "push", aud: "git", exp: "2026-11-29T10:05:00Z" } }, [["Harness", ["claude-code"]], ["Grant", ["push"]], ["Expires", ["2026-11-29 10:05:00 UTC"]]]],
    ["a served tool list of a server", "straza.audit.mcp", { ...CALL, event: "tools.list", tool: "", toolName: "", reason: "catalog served", count: 5 }, [["Harness", ["claude-code"]], ["Server", ["ticketdesk"]], ["Tools", ["5"]]]],
    ["a served tool list on /mcp, which names no server", "straza.audit.mcp", { ...CALL, event: "tools.list", app: "", tool: "", toolName: "", count: 47 }, [["Harness", ["claude-code"]], ["Tools", ["47"]]]],
    ["a served view list", "straza.audit.mcp", { ...CALL, event: "resources.list", tool: "", toolName: "", reason: "views served", count: 1 }, [["Harness", ["claude-code"]], ["Server", ["ticketdesk"]], ["Views", ["1"]]]],
    ["a view read", "straza.audit.mcp", { ...CALL, event: "resources.read", tool: "", toolName: "", reason: "view served", uri: "ui://ticketdesk/board" }, [["Harness", ["claude-code"]], ["Server", ["ticketdesk"]], ["View", ["ui://ticketdesk/board"]]]],
    ["a draft submit, whose record holds the size of its arguments", "straza.audit.mcp", { ...CALL, app: "straza", toolName: "draft_submit", argumentsDigest: "9f2c", argumentsSize: 412 }, [["Harness", ["claude-code"]], ["Arguments", ["412 bytes"]]]],
    ["a call that sent two files, one line each", "straza.audit.mcp", example("valid-audit-mcp-files"), [["Role", ["appstore-publishers"]], ["Harness", ["claude-code/2.1.0"]], ["Files", ["start.png, 182 KB, image/png, SHA-256 9d282d43e7e1", "settings.png, 96.3 KB, image/png, SHA-256 8cec5900db3a"]]]],
    ["a refused call that names a file", "straza.audit.mcp", { ...CALL, effect: "deny", files: [{ field: "body", name: "app.aab", type: "application/zip", size: 26_100_000, sha256: "3f5a9c0b12de4711" }] }, [["Harness", ["claude-code"]], ["Files", ["app.aab, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de"]]]],
    ["a call, which names its server under What ran and no count", "straza.audit.mcp", { ...CALL, count: 3 }, [["Harness", ["claude-code"]]]],

    // A call's end keeps the facts it had.
    ["a call's end through a role", "straza.audit.mcp", { session: "s-1", user: USER_ID, harness: "claude-code", event: "tool.post", tool: "mcp.call", app: "ticketdesk", toolName: "close_ticket", ruleId: "", setName: "", snapshot: SNAP, call: ROW, outcome: "ok", durationMs: 12, bindingId: ROW, role: "ticket-agents" }, [["Role", ["ticket-agents"]]]],

    // Sign-in and session records.
    ["a sign-in", "straza.audit.authn", { action: "login", outcome: "success", via: "id-token", user: "triage-agent", userId: USER_ID, session: "s-1", harness: "claude-code", sourceIp: "172.18.0.15", userAgent: "Go-http-client/1.1" }, [["Outcome", ["success"]], ["Sign-in", ["id-token"]], ["Address", ["172.18.0.15"]], ["Client", ["Go-http-client/1.1"]], ["Harness", ["claude-code"]]]],
    ["a refused approver token, with its device", "straza.audit.authn", { action: "login", outcome: "failure", via: "approver-token", reason: "the approver token was replaced by a newer one", device: "apd_01a21e75", user: "dana", userId: ACTOR_ID, sourceIp: "172.18.0.1" }, [["Outcome", ["failure"]], ["Sign-in", ["approver-token"]], ["Address", ["172.18.0.1"]], ["Device", ["apd_01a21e75"]]]],
    ["a session's end", "straza.audit.authn", { action: "session.end", outcome: "idle-closed", reason: "idle past two token TTLs", session: "s-1", userId: USER_ID, sourceIp: "172.18.0.16", userAgent: "curl/8.14.1" }, [["Outcome", ["idle-closed"]], ["Address", ["172.18.0.16"]], ["Client", ["curl/8.14.1"]]]],

    // Approval records.
    ["a request with the agent's justification", "straza.audit.approval", { phase: "request", approvalId: ROW, session: "s-1", user: USER_ID, rule: "ticket-close-hold", set: "ticket-guard", lane: "gateway", summary: "mcp.call ticketdesk:close_ticket", state: "pending", justification: "the customer confirmed the fix" }, [["Justification", ["the customer confirmed the fix"]], ["Policy", ["ticket-guard"]], ["Request", [ROW]]]],
    ["an answer signed on a phone", "straza.audit.approval", { phase: "resolution", approvalId: ROW, rule: "ticket-close-hold", set: "ticket-guard", lane: "gateway", state: "approved", decidedBy: ACTOR_ID, channel: "phone", decidedDeviceId: "apd_01a21e13" }, [["Policy", ["ticket-guard"]], ["Channel", ["phone"]], ["Signed with", ["apd_01a21e13"]], ["Request", [ROW]]]],
    ["an answer from before revision 19, with no channel", "straza.audit.approval", { phase: "resolution", approvalId: ROW, rule: "ticket-close-hold", set: "ticket-guard", state: "denied", decidedBy: ACTOR_ID }, [["Policy", ["ticket-guard"]], ["Request", [ROW]]]],
    ["a used approval", "straza.audit.approval", { phase: "consumed", approvalId: ROW, rule: "ticket-close-hold", set: "ticket-guard", state: "approved", channel: "console", consumedBy: "s-1", consumedAt: "2026-11-27T17:45:47Z" }, [["Policy", ["ticket-guard"]], ["Channel", ["console"]], ["Request", [ROW]], ["Used", ["2026-11-27 17:45:47 UTC"]]]],

    // Admin and identity records.
    ["a published server", "straza.audit.admin", { ...ADMIN, action: "apps.install", app: "ticketdesk", adminRole: "mcp-admin-ticketdesk", draft: "206", runtime: "remote", update: false }, [["Via", ["session"]], ["Server", ["ticketdesk"]], ["Runtime", ["remote"]], ["Admin role", ["mcp-admin-ticketdesk"]], ["Draft", ["206"]]]],
    ["a paused server", "straza.audit.admin", { ...ADMIN, action: "apps.disable", app: "ticketdesk", adminRole: "mcp-admin-ticketdesk", status: "stopped" }, [["Via", ["session"]], ["Server", ["ticketdesk"]], ["Status", ["stopped"]], ["Admin role", ["mcp-admin-ticketdesk"]]]],
    ["an access row on every ticket", "straza.audit.admin", { ...ADMIN, actorVia: "api-token", action: "apps.binding.create", app: "ticketdesk", role: "ticket-agents", tools: ["*"], covers: { every: true }, draft: "33" }, [["Role", ["ticket-agents"]], ["Via", ["api-token"]], ["Server", ["ticketdesk"]], ["Tools", ["*"]], ["Covers", ["every"]], ["Draft", ["33"]]]],
    ["an access row on some tickets", "straza.audit.admin", { ...ADMIN, action: "apps.binding.create", app: "ticketdesk", role: "ticket-agents", tools: ["close_ticket", "get_ticket"], covers: { objects: [{ id: "7", value: "TCK-7" }, { id: "9", value: "TCK-9" }] } }, [["Role", ["ticket-agents"]], ["Via", ["session"]], ["Server", ["ticketdesk"]], ["Tools", ["close_ticket", "get_ticket"]], ["Covers", ["TCK-7", "TCK-9"]]]],
    ["a server's secret", "straza.audit.admin", { ...ADMIN, action: "apps.secret.set", app: "ticketdesk", role: "", scope: "app" }, [["Via", ["session"]], ["Server", ["ticketdesk"]], ["Scope", ["app"]]]],
    ["an admin API token", "straza.audit.admin", { ...ADMIN, action: "api-token.create", id: "t-1", name: "ticket-scim", scope: "scim:read,scim:write" }, [["Name", ["ticket-scim"]], ["Via", ["session"]], ["Scope", ["scim:read,scim:write"]]]],
    ["a business role", "straza.audit.admin", { ...ADMIN, action: "roles.implication.create", draft: "108", implies: "ticket-readers", impliesId: "r-2", role: "support", target: "r-1" }, [["Role", ["support"]], ["Via", ["session"]], ["Includes", ["ticket-readers"]], ["Draft", ["108"]], ["Target", ["r-1"]]]],
    ["a created policy, whose name reads as the policy", "straza.audit.admin", { ...ADMIN, action: "policy.create", draft: "209", id: "p-1", name: "ticket-guard", priority: 100 }, [["Policy", ["ticket-guard"]], ["Via", ["session"]], ["Priority", ["100"]], ["Draft", ["209"]]]],
    ["a policy turned on", "straza.audit.admin", { ...ADMIN, action: "policy.activate", draft: "210", id: "p-1", name: "ticket-guard", snapshot: SNAP }, [["Policy", ["ticket-guard"]], ["Via", ["session"]], ["Version", [SNAP]], ["Draft", ["210"]]]],
    ["a role's group in Entra, whose name stays a name", "straza.audit.admin", { action: "entra.group.update", role: "ticket-readers", roleId: "r-2", group: "28685fdb", name: "Straza: ticket-readers" }, [["Role", ["ticket-readers"]], ["Group", ["28685fdb"]], ["Name", ["Straza: ticket-readers"]]]],
    ["a draft an agent created", "straza.audit.admin", { ...ADMIN, action: "draft.create", client: "claude-code", digest: "449e", door: "straza-app", draft: "94", items: [{ kind: "PolicySet", name: "ticket-guard", op: "put" }, { kind: "Role", name: "ticket-old", op: "remove" }, { kind: "App", name: "ticketdesk", op: "off" }, { kind: "Widget", name: "w-1", op: "spin" }], revision: 1, sponsor: "dana", sponsorId: ACTOR_ID }, [["Via", ["session"]], ["Draft", ["94"]], ["Items", ["Policy ticket-guard put", "Role ticket-old removed", "MCP server ticketdesk turned off", "Widget w-1 spin"]], ["Client", ["claude-code"]], ["Sponsor", ["dana"]]]],
    ["a checked draft with its findings", "straza.audit.admin", { action: "draft.check", draft: "132", refused: [], revision: 2, risks: ["agent.guardrail", "widens"], snapshot: SNAP }, [["Version", [SNAP]], ["Draft", ["132"]], ["Risks", ["agent.guardrail", "widens"]]]],
    ["a published draft", "straza.audit.admin", { ...ADMIN, action: "draft.publish", client: "session", draft: "180", items: [{ kind: "PolicySet", name: "ticket-guard", op: "put" }], proposer: "dana", proposerId: ACTOR_ID, proposerVia: "session", snapshot: SNAP }, [["Via", ["session"]], ["Version", [SNAP]], ["Draft", ["180"]], ["Items", ["Policy ticket-guard put"]], ["Proposed by", ["dana"]], ["Client", ["session"]]]],
    ["a discarded draft another publish closed", "straza.audit.admin", { ...ADMIN, action: "draft.discard", draft: "124", revision: 1, closedBy: "125", reason: "closed by draft 125" }, [["Via", ["session"]], ["Draft", ["124"]], ["Closed by", ["125"]]]],
    ["refused findings, read only on a check", "straza.audit.admin", { ...ADMIN, action: "draft.update", draft: "132", refused: ["x"], risks: ["y"] }, [["Via", ["session"]], ["Draft", ["132"]]]],
    ["a promoted signing key", "straza.audit.admin", { action: "signing-keys.promote", kid: "ddc8700b", previous_kid: "183714c3", purpose: "session" }, [["Purpose", ["session"]], ["Key", ["ddc8700b"]], ["Replaced", ["183714c3"]]]],
    ["a created AI agent", "straza.audit.admin", { ...ADMIN, action: "user.create", kind: "nhi", origin: "scim", target: USER_ID, user: USER_ID, userType: "agent", username: "triage-agent" }, [["User", ["triage-agent"]], ["Origin", ["scim"]], ["Via", ["session"]], ["Kind", ["AI agent"]], ["Target", [USER_ID]]]],
    ["a created person", "straza.audit.admin", { ...ADMIN, action: "user.create", kind: "human", origin: "admin", target: USER_ID, user: USER_ID, username: "erin" }, [["User", ["erin"]], ["Origin", ["admin"]], ["Via", ["session"]], ["Kind", ["person"]], ["Target", [USER_ID]]]],
    ["a created user of a kind this console does not know", "straza.audit.admin", { action: "user.create", kind: "robot", user: USER_ID, username: "r2" }, [["User", ["r2"]], ["Kind", ["robot"]]]],
    ["a user cut off with the sessions it ended", "straza.audit.identity", { action: "user.killed", origin: "admin", reason: "user disabled by admin", sessionsRevoked: 0, user: USER_ID }, [["Origin", ["admin"]], ["Sessions ended", ["0"]]]],
    ["a stand-down of sessions", "straza.audit.admin", { ...ADMIN, action: "sessions.bulk-revoke", count: 3, target: USER_ID, reason: "laptop lost" }, [["Via", ["session"]], ["Sessions ended", ["3"]], ["Target", [USER_ID]]]],
    ["a lift another lock held", "straza.audit.identity", { action: "user.lift.blocked", heldBy: ["admin", "entra"], origin: "scim", user: USER_ID }, [["Origin", ["scim"]], ["Held by", ["admin", "Entra"]]]],
    ["an AI agent's key", "straza.audit.admin", { ...ADMIN, action: "nhi-key.set", fingerprint: "sha256:fa52", target: USER_ID, user: USER_ID, username: "triage-agent" }, [["User", ["triage-agent"]], ["Via", ["session"]], ["Fingerprint", ["sha256:fa52"]], ["Target", [USER_ID]]]],
    ["an enroll token for a phone", "straza.audit.admin", { ...ADMIN, action: "enroll-token.create", channel: "mobile", self: true, target: ACTOR_ID, user: ACTOR_ID, username: "dana" }, [["User", ["dana"]], ["Via", ["session"]], ["Channel", ["mobile"]], ["Target", [ACTOR_ID]]]],
    ["an enrolled approver phone", "straza.audit.admin", { ...ADMIN, actorVia: "enroll-token", action: "approver.enroll", device: "apd_1", name: "dana's phone", platform: "android", target: "apd_1", user: ACTOR_ID, username: "dana" }, [["User", ["dana"]], ["Name", ["dana's phone"]], ["Via", ["enroll-token"]], ["Platform", ["android"]], ["Target", ["apd_1"]]]],
    ["an enrolled phone that waits to be allowed", "straza.audit.admin", example("valid-audit-admin-approver-enroll-pending"), [["User", ["judy"]], ["Name", ["Pixel 8"]], ["Via", ["enroll-token"]], ["Platform", ["android"]], ["State", ["pending"]], ["Target", [NEW_DEVICE]]]],
    ["a new phone allowed on another", "straza.audit.admin", example("valid-audit-admin-approver-allow"), [...ANSWERED, ["Answered on", ["iPhone 17"]], ["Answer", ["allow"]], ["Target", [NEW_DEVICE]]]],
    ["a new phone denied on another that has no name", "straza.audit.admin", { ...example("valid-audit-admin-approver-allow"), byName: "", decision: "deny" }, [...ANSWERED, ["Answer", ["deny"]], ["Target", [NEW_DEVICE]]]],
    ["a phone that went back to an app that cannot confirm a device", "straza.audit.admin", { action: "approver.confirm-lost", actor: "judy", actorId: ACTOR_ID, actorVia: "approver-token", target: "apd_1", device: "apd_1", user: ACTOR_ID, username: "judy", platform: "android", name: "Pixel 8", previousAppBuild: 39, appBuild: 38, reason: "the phone reports an app that cannot confirm a device" }, [["User", ["judy"]], ["Name", ["Pixel 8"]], ["Via", ["approver-token"]], ["Platform", ["android"]], ["App build", ["38"]], ["Previous build", ["39"]], ["Target", ["apd_1"]]]],
    ["a state, an answer and a device name on an action they do not belong to", "straza.audit.admin", { action: "entra.sponsor.unresolved", state: "several", decision: "allow", byName: "iPhone 17" }, []],
    ["an enrolled machine key", "straza.audit.identity", { action: "device.enrolled", authTime: "2026-11-25T19:05:36Z", custody: "account", device: "d-1", signIn: "browser", user: USER_ID }, [["Custody", ["account"]], ["Sign-in", ["browser"]]]],
    ["a refused SCIM write", "straza.audit.admin", { ...ADMIN, actorVia: "api-token", action: "scim.refused", httpStatus: 409, scimType: "uniqueness", route: "POST /scim/v2/Users", target: USER_ID, username: "triage-agent" }, [["User", ["triage-agent"]], ["Route", ["POST /scim/v2/Users"]], ["Via", ["api-token"]], ["HTTP status", ["409"]], ["SCIM error", ["uniqueness"]], ["Target", [USER_ID]]]],
    ["a server's object list", "straza.audit.admin", { action: "apps.objects.list", app: "ticketdesk", count: 10, joined: 10, left: 0, outcome: "ok", target: "a-1", tool: "ticket_list", type: "ticket", version: 1 }, [["Server", ["ticketdesk"]], ["Outcome", ["ok"]], ["Objects", ["10"]], ["Joined", ["10"]], ["Left", ["0"]], ["Target", ["a-1"]]]],
    ["a held pass of a role's group", "straza.audit.admin", { action: "entra.pass.held", role: "ticket-readers", roleId: "r-2", group: "28685fdb", removals: 7, holders: 10, reason: "7 of 10" }, [["Role", ["ticket-readers"]], ["Group", ["28685fdb"]], ["Removals", ["7"]], ["Holders", ["10"]]]],
    ["an agent's sponsor from Entra", "straza.audit.admin", { action: "entra.sponsor.resolved", entraAgentId: "595c", sponsor: "dana", user: USER_ID, username: "triage-agent" }, [["User", ["triage-agent"]], ["Sponsor", ["dana"]]]],
    ["a replayed audit sink", "straza.audit.admin", { ...ADMIN, action: "sink.replay", sink: "siem", replayed: 12, remaining: 0, stopped: false }, [["Via", ["session"]], ["Sink", ["siem"]], ["Replayed", ["12"]], ["Remaining", ["0"]]]],
    ["counts and tallies on an action they do not belong to", "straza.audit.admin", { action: "user.update", count: 4, joined: 1, left: 2, sink: "siem", replayed: 3, remaining: 5 }, []],
    ["a revocation", "straza.revocation.user", { user: USER_ID, reason: "deactivated via SCIM", origin: "scim" }, [["Origin", ["scim"]]]],
    ["a replay that failed", "straza.audit.admin", example("valid-audit-admin-sink-replay-failed"), [["Via", ["session"]], ["Outcome", ["failed"]], ["Sink", ["siem"]], ["Replayed", ["37"]]]],
    ["a read of a recorded conversation", "straza.audit.admin", example("valid-audit-admin-transcripts-read"), [["Person", ["kim"]], ["Route", ["GET /v1/admin/conversations/{id}/turns"]], ["Via", ["session"]], ["Target", ["0197fa3d-1111-7abc-9def-000000000001"]]]],
    ["a search of one person's recorded text", "straza.audit.admin", example("valid-audit-admin-transcripts-list"), [["Person", ["kim"]], ["Route", ["GET /v1/admin/transcripts/search"]], ["Via", ["api-token"]], ["Rows", ["3"]], ["Search", ["yes"]]]],
    ["a list of everybody's conversations, with somebody whose user is deleted", "straza.audit.admin", example("valid-audit-admin-transcripts-list-people"), [["Route", ["GET /v1/admin/conversations"]], ["Via", ["login"]], ["Rows", ["50"]], ["Persons", ["kim", "0197fa3c-0000-7abc-9def-000000000012", "altair"]]]],
    ["a search that found nothing", "straza.audit.admin", { ...ADMIN, action: "transcripts.list", route: "GET /v1/admin/conversations", rows: 0, searched: true, users: [], usernames: [] }, [["Route", ["GET /v1/admin/conversations"]], ["Via", ["session"]], ["Rows", ["0"]], ["Search", ["yes"]]]],
    ["a search of one person's text that found nothing", "straza.audit.admin", { ...ADMIN, action: "transcripts.list", rows: 0, searched: true, user: USER_ID, username: "kim", users: [], usernames: [] }, [["Person", ["kim"]], ["Via", ["session"]], ["Rows", ["0"]], ["Search", ["yes"]]]],
    ["a list of ten people", "straza.audit.admin", listOf(10), [["Rows", ["50"]], ["Persons", AGENTS.slice(0, 10)]]],
    ["a list of eleven people", "straza.audit.admin", listOf(11), [["Rows", ["50"]], ["Persons", [...AGENTS.slice(0, 10), "and 1 more"]]]],
    ["a list of 22 people", "straza.audit.admin", listOf(22), [["Rows", ["50"]], ["Persons", [...AGENTS.slice(0, 10), "and 12 more"]]]],
    ["a change that needs a second person", "straza.audit.admin", example("valid-audit-admin-admin-refused-second-person"), [["Route", ["POST /v1/admin/drafts/{id}/publish"]], ["Via", ["session"]], ["HTTP status", ["409"]], ["Code", ["second_person"]], ["Target", ["41"]]]],
    ["a database taken a migration back", "straza.audit.admin", { ...example("valid-audit-admin-database-step-down"), approvals: ["apr-1", "apr-2"] }, [["From migration", ["54"]], ["To migration", ["53"]], ["Rows removed", ["MCP servers: 1", "Secrets and connections: 3", "Role assignments: 4", "Roles: 1", "Access rows: 2"]], ["Servers", ["inventory-api"]], ["Roles", ["mcp-admin-inventory-api"]], ["Ended requests", ["apr-1", "apr-2"]]]],
    ["a step that removed rows of every other table", "straza.audit.admin", { action: "database.step-down", from: 40, to: 39, removed: { approver_devices: 2, devices: 5, object_lists: 1, objects: 10, role_implications: 3, conversations: 300, session_calls: 900, session_calls_cursor: 1 } }, [["From migration", ["40"]], ["To migration", ["39"]], ["Rows removed", ["Approver phones and browsers: 2", "Machines: 5", "Object lists: 1", "Objects: 10", "Included roles: 3", "conversations: 300", "session_calls: 900", "session_calls_cursor: 1"]]]],
    ["a step that removed nothing", "straza.audit.admin", { action: "database.step-down", from: 58, to: 57, reason: "run on the server host with strazad migrate --to", removed: {} }, [["From migration", ["58"]], ["To migration", ["57"]]]],
    ["a secret that went with its role", "straza.audit.admin", example("valid-audit-admin-apps-secret-remove-role-deleted"), [["Role", ["github-writers"]], ["Via", ["session"]], ["Server", ["github"]], ["Draft", ["42"]]]],
    ["a removed server with the connections of its people", "straza.audit.admin", example("valid-audit-admin-apps-remove-connections"), [["Via", ["session"]], ["Server", ["github"]], ["Admin role", ["mcp-admin-github"]], ["Connections removed", ["212"]], ["Draft", ["43"]]]],
    ["the members of those records on an action they do not belong to", "straza.audit.admin", { action: "user.update", rows: 3, searched: true, from: 2, to: 1, removed: { apps: 1 }, apps: ["a"], roles: ["r"], approvals: ["p"], connectionsRemoved: 4 }, []],

    // The loss record of a straza client.
    ["the loss record of a client", "straza.audit.tool", { session: "s-1", user: USER_ID, event: "audit.dropped", reason: "lost 2 records", droppedRecords: 2, oversizeRecords: 0, evictedFiles: 0, evictedRecords: 0, refusedCalls: 0, dropEvents: 2, unwrittenRecords: 2, firstDrop: "2026-11-26T21:16:50Z", lastDrop: "2026-11-26T21:18:05Z" }, [["Dropped", ["2"]], ["Oversize", ["0"]], ["Evicted", ["0"]], ["Refused calls", ["0"]], ["Unwritten", ["2"]], ["First", ["2026-11-26 21:16:50 UTC"]], ["Last", ["2026-11-26 21:18:05 UTC"]]]],
    ["the record of uploaded records that strazad refused", "straza.audit.tool", example("valid-audit-tool-audit-refused"), [["Refused", ["14"]], ["Named session", ["0197f0aa-2222-7abc-9def-000000000002"]], ["First record", ["3c5d7e9f-1a2b-4c3d-8e4f-9c0d1e2f3a4b"]]]],

    // Sentinel verdicts.
    ["a windowed sentinel verdict", "straza.audit.sentinel", { session: "s-1", detector: "denyBurst", severity: "warn", reason: "9 refusals in 60 s", evidence: ["e1", "e2", "e3"], window: "60s" }, [["Window", ["60s"]], ["Evidence", ["3"]]]],
    ["a sentinel verdict with no window", "straza.audit.sentinel", { session: "s-1", detector: "credentialEcho", severity: "critical", reason: "the server echoed the credential", evidence: ["e1"] }, [["Evidence", ["1"]]]],

    // A capture record names no fact.
    ["a recorded prompt", "straza.audit.prompt", { session: "s-1", user: USER_ID, harness: "claude-code", contentBytes: 45, mode: "verbatim", contentHash: "sha256:3dbe", truncated: false }, []],
  ])("reads %s", (_, type, data, want) => {
    expect(read(recordFacts(ce(type, data), NOBODY))).toEqual(want);
  });

  // The User fact leads an admin record, because its Who is the actor.
  it.each([
    ["the name the server resolved", { about: "erin", username: "dana" }, { user: USER_ID, username: "erin-old", actorId: ACTOR_ID }, "erin"],
    ["the record's username", NOBODY, { user: USER_ID, username: "erin", actorId: ACTOR_ID }, "erin"],
    ["the Who name when the actor acted on itself", { about: "", username: "dana" }, { user: ACTOR_ID, actorId: ACTOR_ID }, "dana"],
    ["the user id when the server named nobody and the actor is someone else", { about: "", username: "dana" }, { user: USER_ID, actorId: ACTOR_ID }, USER_ID],
    ["the user id when the actor acted on itself and the server named nobody", NOBODY, { user: ACTOR_ID, actorId: ACTOR_ID }, ACTOR_ID],
  ])("names the user an admin record was about by %s", (_, who, data, want) => {
    const facts = recordFacts(ce("straza.audit.admin", { action: "user.lock", ...data }), who);
    expect(facts[0]).toEqual({ label: "User", values: [want], draw: "pill" });
  });

  it("names the person whose text was read by the name the server resolved", () => {
    expect(recordFacts(ce("straza.audit.admin", { action: "transcripts.read", user: USER_ID, username: "kim-old", actorId: ACTOR_ID }), { about: "kim", username: "dana" })).toEqual([{ label: "Person", values: ["kim"], draw: "pill" }]);
  });

  it("names no user on a record of another type", () => {
    expect(recordFacts(ce("straza.audit.identity", { action: "user.reactivated", user: USER_ID, actorId: USER_ID }), { about: "erin", username: "dana" }).map((f) => f.label)).not.toContain("User");
  });

  it.each([
    ["Credential", "pill"], ["Roles checked", "pill"], ["Grant", "tag"], ["Expires", "pill"], ["Arguments", "pill"],
    ["Outcome", "tag"], ["Sign-in", "tag"], ["Channel", "tag"], ["Via", "tag"], ["Status", "tag"], ["Kind", "tag"],
    ["Custody", "tag"], ["Platform", "tag"], ["Purpose", "tag"], ["Scope", "tag"], ["Runtime", "tag"], ["SCIM error", "tag"],
    ["Held by", "tag"], ["Risks", "tag"], ["Answered on", "pill"], ["Answer", "tag"], ["State", "tag"], ["App build", "pill"], ["Previous build", "pill"], ["Justification", "words"], ["Items", "lines"], ["Code", "tag"], ["Search", "pill"], ["Rows removed", "lines"], ["Ended requests", "pill"], ["Origin", "pill"], ["Target", "pill"],
  ])("draws %s as a %s", (label, draw) => {
    const all = [
      recordFacts(ce("straza.audit.mcp", { ...CALL, credentialSource: "own", rolesChecked: ["a"], event: "grant", grant: { op: "fetch", exp: "2026-11-29T10:05:00Z" }, argumentsSize: 2 }), NOBODY),
      recordFacts(ce("straza.audit.authn", { action: "login", outcome: "success", via: "password" }), NOBODY),
      recordFacts(ce("straza.audit.approval", { phase: "request", channel: "phone", justification: "because" }), NOBODY),
      recordFacts(ce("straza.audit.admin", { action: "draft.check", actorVia: "session", status: "running", kind: "nhi", custody: "user", platform: "ios", purpose: "session", scope: "role", runtime: "oci", scimType: "invalidValue", heldBy: ["admin"], risks: ["r"], items: [{ kind: "Role", name: "x", op: "put" }], origin: "scim", target: "t" }), NOBODY),
      recordFacts(ce("straza.audit.admin", example("valid-audit-admin-approver-allow")), NOBODY),
      recordFacts(ce("straza.audit.admin", { action: "approver.confirm-lost", previousAppBuild: 39, appBuild: 38 }), NOBODY),
      recordFacts(ce("straza.audit.admin", example("valid-audit-admin-approver-enroll-pending")), NOBODY),
      recordFacts(ce("straza.audit.admin", example("valid-audit-admin-transcripts-list")), NOBODY),
      recordFacts(ce("straza.audit.admin", example("valid-audit-admin-admin-refused-second-person")), NOBODY),
      recordFacts(ce("straza.audit.admin", { ...example("valid-audit-admin-database-step-down"), approvals: ["apr-1"] }), NOBODY),
    ].flat();
    expect(all.find((f) => f.label === label)?.draw).toBe(draw);
  });
});

describe("factGroup", () => {
  it.each([
    ["a decision", "straza.audit.mcp", { effect: "deny" }, "decision"],
    ["a hook decision", "straza.audit.tool", { effect: "allow" }, "decision"],
    ["a call's end", "straza.audit.mcp", { event: "tool.post", outcome: "ok" }, "call"],
    ["the loss record", "straza.audit.tool", { event: "audit.dropped" }, "loss"],
    ["the record of refused uploads", "straza.audit.tool", { event: "audit.refused" }, "loss"],
    ["a sign-in", "straza.audit.authn", { action: "login" }, "authn"],
    ["an approval", "straza.audit.approval", { phase: "request" }, "approval"],
    ["a sentinel verdict", "straza.audit.sentinel", { detector: "denyBurst" }, "sentinel"],
    ["an admin change", "straza.audit.admin", { action: "roles.assign" }, "admin"],
    ["an identity record", "straza.audit.identity", { action: "user.killed" }, "admin"],
    ["a revocation", "straza.revocation.session", { session: "s-1" }, "admin"],
    ["a recorded reply", "straza.audit.reply", { mode: "verbatim" }, null],
  ])("puts %s in its group", (_, type, data, want) => {
    expect(factGroup(ce(type, data))).toBe(want);
  });

  it("puts a record that does not parse in no group", () => {
    expect(factGroup(null)).toBeNull();
    expect(recordFacts(null, NOBODY)).toEqual([]);
  });
});

describe("recordDetail", () => {
  it.each([
    ["a recheck's detail", "straza.audit.admin", { action: "apps.recheck", app: "ticketdesk", status: "degraded", detail: "calling \"tools/list\": failed to read body" }, "calling \"tools/list\": failed to read body"],
    ["no detail on an admin change that has none", "straza.audit.admin", { action: "apps.recheck", status: "running" }, ""],
    ["no detail on a decision", "straza.audit.mcp", { effect: "deny", detail: "x" }, ""],
  ])("reads %s", (_, type, data, want) => {
    expect(recordDetail(ce(type, data))).toBe(want);
  });
});
