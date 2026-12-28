import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { type Row, actionLabel, actionNames, callDuration, callOutcomeOf, callOutcomeTone, callOutcomeWord, ceRow, errorClassHelp, errorClassWord, objectOf, quiet, recordOutcome, rowLabel, rowType, csvOf, effectTone, effectWord, foldAdjacent, joinCallEnds, parseCE, searchLine, sentinelWhat, sevTone, shortType, shownReason, systemActor, typeMatches, typeWord, whyOf } from "./audit-words";
import type { AuditRow } from "./api";

// The readers of the Audit screen, read once here so the screen and its
// sheet render the same reading of a record. Every record below is the
// shape strazad writes on the chain.

const SESSION = "0199cf12-4b1e-7a3c-9d21-0b6e4f2a8c10";
const USER_ID = "0198b2c1-77aa-7f00-8e12-3c4d5e6f7a80";

// rec wraps a CloudEvent the way GET /v1/admin/audit answers it.
const rec = (seq: number, ce: unknown, extra: Partial<AuditRow> = {}): AuditRow =>
  ({ seq, ce: JSON.stringify(ce), hash: "h" + seq, prevHash: "h" + (seq - 1), ...extra });

const tool = rec(4210, {
  type: "straza.audit.tool", time: "2026-09-12T10:45:01Z",
  data: { session: SESSION, user: USER_ID, tool: "shell.exec", command: "rm -rf ./build", effect: "deny", ruleId: "no-destructive-delete", setName: "dev-guardrails", reason: "Straza: destructive delete is refused for role dev" },
}, { username: "joe-java-developer-agent" });

const mcp = rec(4209, {
  type: "straza.audit.mcp", time: "2026-09-12T10:44:58Z",
  data: { session: SESSION, user: USER_ID, app: "midpoint", toolName: "assign_role", arguments: "{\"role\":\"sre\"}", effect: "approve", ruleId: "iga-writes", setName: "iga" },
}, { username: "joe-java-developer-agent" });

const approval = rec(4205, {
  type: "straza.audit.approval", time: "2026-09-12T10:31:45Z",
  data: { summary: "mcp.call midpoint:assign_role", state: "approved", decidedBy: "0198b2c1-9999-7f00-8e12-3c4d5e6f7a80", decidedReason: "reviewed the target, fine", rule: "iga-writes", user: USER_ID },
}, { username: "joe-java-developer-agent", decidedByUsername: "judy" });

const prompt = rec(4208, {
  type: "straza.audit.prompt", time: "2026-09-12T10:44:20Z",
  data: { session: SESSION, user: USER_ID, contentBytes: 412, mode: "redact", contentHash: "sha256:8f43c1a09b2e7d5f4411", content: "the registry key is AKIAIOSFODNN7EXAMPLE" },
}, { username: "joe-java-developer-agent" });

const sentinel = rec(4211, {
  type: "straza.audit.sentinel", time: "2026-09-12T10:45:30Z",
  data: { session: SESSION, detector: "burst-deny", severity: "critical", evidence: [1, 2, 3, 4, 5, 6, 7, 8, 9], reason: "9 refusals in 60 s in one session" },
});

const admin = rec(4218, {
  type: "straza.audit.admin", time: "2026-09-12T10:51:07Z",
  data: { action: "user.unlock carol", user: USER_ID },
}, { username: "alice" });

describe("ceRow", () => {
  it("reads a tool decision as the command, its effect and the rule that refused it", () => {
    const r = ceRow(tool);
    expect(r.seq).toBe(4210);
    expect(r.type).toBe("straza.audit.tool");
    expect(r.username).toBe("joe-java-developer-agent");
    expect(r.tool).toBe("shell.exec");
    expect(r.what).toBe("rm -rf ./build");
    expect(r.effect).toBe("deny");
    expect(r.reason).toBe("Straza: destructive delete is refused for role dev");
    expect(r.session).toBe(SESSION);
    expect(r.sentinel).toBe(false);
    expect(r.time).toBe("2026-09-12T10:45:01Z");
  });

  it("reads an MCP call as the upstream tool with its arguments, and falls back to the rule id for the reason", () => {
    const r = ceRow(mcp);
    expect(r.what).toBe("midpoint.assign_role · {\"role\":\"sre\"}");
    expect(r.effect).toBe("approve");
    expect(effectWord(r.effect)).toBe("needs approval");
    expect(r.reason).toBe("policy rule iga-writes");
  });

  it("reads an unclassified harness tool as its own name with its arguments", () => {
    const lsp = rec(6997, {
      type: "straza.audit.tool", time: "2026-11-10T21:31:56Z",
      data: { session: SESSION, user: USER_ID, harness: "claude-code", event: "tool.pre", tool: "other", app: "", toolName: "LSP", arguments: "{\"character\":7,\"filePath\":\"/w/main.go\",\"line\":12,\"operation\":\"goToDefinition\"}", command: "", effect: "deny", ruleId: "", setName: "" },
    }, { username: "ci-agent" });
    const r = ceRow(lsp);
    expect(r.tool).toBe("other");
    expect(r.what).toBe("LSP · {\"character\":7,\"filePath\":\"/w/main.go\",\"line\":12,\"operation\":\"goToDefinition\"}");
  });

  it("names the harness's own tool behind a classified kind, with its input when nothing else says what it did", () => {
    const data = { session: SESSION, user: USER_ID, harness: "claude-code", event: "tool.pre", app: "", command: "", effect: "allow", ruleId: "", setName: "" };
    const skill = ceRow(rec(7301, { type: "straza.audit.tool", time: "2026-11-11T09:14:02Z", data: { ...data, tool: "file.read", nativeTool: "Skill", arguments: "{\"skill\":\"deploy\"}" } }));
    expect(skill.tool).toBe("file.read");
    expect(skill.what).toBe("Skill · {\"skill\":\"deploy\"}");
    const write = ceRow(rec(7302, { type: "straza.audit.tool", time: "2026-11-11T09:14:03Z", data: { ...data, tool: "file.write", nativeTool: "Write", paths: ["/w/a.txt"], arguments: "{\"content\":\"body\",\"file_path\":\"/w/a.txt\"}" } }));
    expect(write.what).toBe("Write · /w/a.txt");
    const older = ceRow(rec(7303, { type: "straza.audit.tool", time: "2026-11-10T09:14:03Z", data: { ...data, tool: "file.read", nativeTool: "Skill" } }));
    expect(older.what).toBe("Skill");
  });

  it("reads an approval as the requester, the action, the verdict and the decider", () => {
    const r = ceRow(approval);
    expect(r.approval).toBe(true);
    expect(r.what).toBe("joe-java-developer-agent's assign role in midpoint approved by judy (policy rule iga-writes)");
    expect(r.effect).toBe("approved");
    expect(r.reason).toBe("reviewed the target, fine");
  });

  it("reads a request that nobody decided with why it ended", () => {
    const expired = (data: Record<string, unknown>) => ceRow(rec(4207, {
      type: "straza.audit.approval", time: "2026-12-05T10:31:45Z",
      data: { phase: "resolution", summary: "mcp.call midpoint:assign_role", state: "expired", rule: "iga-writes", user: USER_ID, ...data },
    }, { username: "joe-java-developer-agent" }));
    expect(expired({}).what).toBe("joe-java-developer-agent's assign role in midpoint expired, nobody decided in time (policy rule iga-writes)");
    const closed = expired({ reason: "the rule or its deciders changed" });
    expect(closed.what).toBe("joe-java-developer-agent's assign role in midpoint expired, the rule or its deciders changed before anybody decided (policy rule iga-writes)");
    expect(closed.reason).toBe("the rule or its deciders changed");
  });

  it("reads a refused approve or deny as refused, with who tried, what they tried and why", () => {
    const refused = (data: Record<string, unknown>) => ceRow(rec(4206, {
      type: "straza.audit.approval", time: "2026-12-05T10:31:45Z",
      data: { phase: "decide-refused", summary: "mcp.call midpoint:assign_role", state: "pending", rule: "iga-writes", user: USER_ID, ...data },
    }, { username: "joe-java-developer-agent" }));
    const own = refused({ triedBy: USER_ID, verdict: "approved", reason: "own request" });
    expect(own.what).toBe("joe-java-developer-agent's assign role in midpoint · approval by joe-java-developer-agent refused (policy rule iga-writes)");
    expect(own.effect).toBe("refused");
    expect(effectTone(own.effect)).toBe("danger");
    expect(effectWord(own.effect)).toBe("refused");
    expect(own.reason).toBe("own request");
    expect(quiet(own)).toBe(false);
    const other = refused({ triedBy: "0198b2c1-9999-7f00-8e12-3c4d5e6f7a80", verdict: "denied", reason: "not an approver for this rule" });
    expect(other.what).toBe("joe-java-developer-agent's assign role in midpoint · denial by 0198b2c1… refused (policy rule iga-writes)");
    expect(other.reason).toBe("not an approver for this rule");
  });

  it("reads a capture record as the reference row and never the captured text", () => {
    const r = ceRow(prompt);
    expect(r.what).toBe("content 412 B · masked · 8f43c1a09b2e…");
    expect(r.what).not.toContain("AKIAIOSFODNN7EXAMPLE");
    expect(r.effect).toBe("");
  });

  it("reads a sentinel verdict as its detector, severity and evidence count", () => {
    const r = ceRow(sentinel);
    expect(r.sentinel).toBe(true);
    expect(r.severity).toBe("critical");
    expect(r.detector).toBe("burst-deny");
    expect(r.evidence).toBe(9);
    expect(r.username).toBe("");
    expect(r.reason).toBe("9 refusals in 60 s in one session");
  });

  it("reads an admin record as its action, with no effect", () => {
    const r = ceRow(admin);
    expect(r.what).toBe("user.unlock carol");
    expect(r.effect).toBe("");
    expect(effectWord(r.effect)).toBe("none");
    expect(shortType(r.type)).toBe("admin");
  });

  it("reads an unparseable record as one that cannot be read, without throwing", () => {
    const r = ceRow({ seq: 9, ce: "{not json", hash: "h9" });
    expect(r.what).toBe("(unreadable record)");
    expect(r.type).toBe("?");
  });
});

describe("foldAdjacent", () => {
  const read = (seq: number): Row => ({ ...ceRow(rec(seq, { type: "straza.audit.tool", time: "2026-09-12T10:49:5" + (seq % 10) + "Z", data: { user: USER_ID, tool: "read", paths: ["src/main/java/Billing.java"], effect: "allow", ruleId: "dev-reads" } }, { username: "joe-java-developer-agent" })) });

  it("collapses a run of identical rows into its newest row with the count and the run's end", () => {
    const rows = [read(4217), read(4216), read(4215), ceRow(tool)];
    const out = foldAdjacent(rows, {});
    expect(out.map((r) => r.seq)).toEqual([4217, 4210]);
    expect(out[0].foldN).toBe(3);
    expect(out[0].foldEnd).toBe(4215);
    expect(out[0].foldOpen).toBe(false);
    expect(out[1].foldN).toBeUndefined();
  });

  it("shows every row of the run once its newest seq is open", () => {
    const rows = [read(4217), read(4216), read(4215)];
    const out = foldAdjacent(rows, { 4217: true });
    expect(out.map((r) => r.seq)).toEqual([4217, 4216, 4215]);
    expect(out[0].foldOpen).toBe(true);
  });

  it("never folds a sentinel verdict, even beside an identical one", () => {
    const out = foldAdjacent([ceRow(sentinel), ceRow(rec(4212, JSON.parse(sentinel.ce)))], {});
    expect(out.map((r) => r.foldN)).toEqual([undefined, undefined]);
  });

  // update is a change the Entra sync made to one user, the way strazad
  // chains it.
  const update = (seq: number, changed: string[], reason: string): Row => ceRow(rec(seq, {
    type: "straza.audit.admin", time: "2026-11-17T09:12:0" + (seq % 10) + "Z",
    data: { action: "user.update", target: USER_ID, user: USER_ID, username: "dan@example.com", changed, origin: "entra", reason },
  }, { username: "dan@example.com" }));

  it.each([
    ["the same change with different reasons", [update(12355, ["status"], "the account is disabled in Entra"), update(12354, ["status"], "the account is enabled in Entra")], [undefined, undefined]],
    ["the same reason with different fields changed", [update(12355, ["display"], "Entra changed the account"), update(12354, ["title"], "Entra changed the account")], [undefined, undefined]],
    ["identical admin records", [update(12355, ["status"], "the account is disabled in Entra"), update(12354, ["status"], "the account is disabled in Entra")], [2]],
    ["repeated reads", [read(4217), read(4216)], [2]],
  ])("on %s, folds only rows that are the same", (_, rows, want) => {
    expect(foldAdjacent(rows, {}).map((r) => r.foldN)).toEqual(want);
  });

  it("keeps two refusals of one command apart when their reasons differ", () => {
    const deny = (seq: number, reason: string) => ceRow(rec(seq, { ...JSON.parse(tool.ce), data: { ...JSON.parse(tool.ce).data, reason } }, { username: "joe-java-developer-agent" }));
    expect(foldAdjacent([deny(4213, "refused for role dev"), deny(4212, "refused for every role")], {}).map((r) => r.foldN)).toEqual([undefined, undefined]);
  });
});

describe("whyOf", () => {
  const why = (data: Record<string, unknown>, type = "straza.audit.tool") => whyOf({ type, time: "2026-09-12T10:45:01Z", data });

  it("says a rule in a policy decided it, with the rule's own reason", () => {
    const w = why({ effect: "deny", ruleId: "no-destructive-delete", setName: "dev-guardrails", reason: "Straza: destructive delete is refused for role dev", snapshot: "sha256:4b1e" });
    expect(w?.outcome).toBe("Denied");
    expect(w?.tone).toBe("danger");
    expect(w?.basis).toBe("Decided by policy rule no-destructive-delete in policy dev-guardrails: Straza: destructive delete is refused for role dev");
    expect(w?.wire).toBe("effect=deny · ruleId=no-destructive-delete · setName=dev-guardrails · snapshot=sha256:4b1e");
  });

  it("says a rule in a policy decided it when the record carries no reason", () => {
    const w = why({ effect: "allow", ruleId: "dev-reads", setName: "dev-guardrails" });
    expect(w?.outcome).toBe("Allowed");
    expect(w?.tone).toBe("ok");
    expect(w?.basis).toBe("Decided by policy rule dev-reads in policy dev-guardrails.");
  });

  it.each([
    ["a rule in a policy, with its reason", { effect: "deny", ruleId: "no-destructive-delete", setName: "dev-guardrails", reason: "refused for role dev" }, "Decided by policy rule no-destructive-delete in policy dev-guardrails: refused for role dev"],
    ["a rule in a policy, with no reason", { effect: "allow", ruleId: "dev-reads", setName: "dev-guardrails" }, "Decided by policy rule dev-reads in policy dev-guardrails."],
    ["no rule, by the reason alone", { effect: "deny", ruleId: "", setName: "", reason: "no rule matched" }, "no rule matched"],
    ["a role-access allowance, by the reason alone", { effect: "allow", ruleId: "", setName: "", default: true, reason: "allowed by role access. No policy rule gates this tool." }, "allowed by role access. No policy rule gates this tool."],
    ["a call the gateway refused before any rule, by the reason alone", { effect: "deny", ruleId: "", setName: "", reason: "Straza: rate limit exceeded for the MCP server \"ticketdesk\" (5 rps)." }, "Straza: rate limit exceeded for the MCP server \"ticketdesk\" (5 rps)."],
    ["no rule and no reason, without inventing a cause", { effect: "deny" }, "No policy rule was recorded for this call."],
    ["no rule and an empty reason", { effect: "deny", ruleId: "", setName: "", reason: "" }, "No policy rule was recorded for this call."],
    ["a request refused for a revocation, by the reason alone", { event: "request", effect: "deny", ruleId: "revoked", setName: "", tool: "", toolName: "", reason: "Straza: this session is revoked." }, "Straza: this session is revoked."],
    ["a request refused for its attestation, by the reason alone", { event: "request", effect: "deny", ruleId: "attestation", setName: "", reason: "Straza: the hook configuration is below governance.minAttestation." }, "Straza: the hook configuration is below governance.minAttestation."],
    ["a record from before revision 20, which names no policy", { effect: "allow", ruleId: "dev-reads" }, "Decided by policy rule dev-reads. The policy's name was not recorded on this record."],
    ["a record from before revision 20, with its reason", { effect: "deny", ruleId: "no-rm", reason: "refused" }, "Decided by policy rule no-rm. The policy's name was not recorded on this record. refused"],
  ])("says the basis of %s", (_, data, want) => {
    expect(why(data)?.basis).toBe(want);
  });

  it("preserves role-access allowance without inventing a denial or pending approval", () => {
    const w = why({ effect: "allow", ruleId: "", setName: "", default: true, reason: "allowed by role access. No policy rule gates this tool." }, "straza.audit.mcp");
    expect(w?.outcome).toBe("Allowed");
    expect(w?.context).toBe("");
  });

  it("sends a held MCP call to Approvals for the outcome, and reads nothing that is not a decision", () => {
    const w = why({ effect: "approve", ruleId: "iga-writes", setName: "iga" }, "straza.audit.mcp");
    expect(w?.outcome).toBe("Needs approval");
    expect(w?.tone).toBe("warn");
    expect(w?.context).toBe("The gateway records the policy's outcome before a person answers. See Approvals for what the person decided.");
    expect(whyOf(parseCE(sentinel.ce))).toBeNull();
    expect(whyOf(parseCE(admin.ce))).toBeNull();
  });
});

describe("effectTone and the lens", () => {
  it("paints a refusal red, an allowance green, a wait amber and everything else plain", () => {
    expect(effectTone("deny")).toBe("danger");
    expect(effectTone("denied")).toBe("danger");
    expect(effectTone("refused")).toBe("danger");
    expect(effectTone("allow")).toBe("ok");
    expect(effectTone("approved")).toBe("ok");
    expect(effectTone("approve")).toBe("warn");
    expect(effectTone("confirm")).toBe("warn");
    expect(effectTone("expired")).toBe("warn");
    expect(effectTone("")).toBe("plain");
  });

  it("narrows to the types of the chosen lens and keeps every record under all records", () => {
    expect(typeMatches("straza.audit.tool", "decisions")).toBe(true);
    expect(typeMatches("straza.audit.mcp", "decisions")).toBe(true);
    expect(typeMatches("straza.audit.prompt", "decisions")).toBe(false);
    expect(typeMatches("straza.audit.prompt", "capture")).toBe(true);
    expect(typeMatches("straza.audit.admin", "all")).toBe(true);
    expect(typeMatches("straza.audit.identity", "straza.audit.identity")).toBe(true);
    expect(typeMatches("straza.audit.admin", "straza.audit.identity")).toBe(false);
  });
});

describe("typeWord", () => {
  it.each([
    ["tool", "tool call"],
    ["mcp", "MCP call"],
    ["approval", "approval"],
    ["prompt", "prompt"],
    ["reply", "reply"],
    ["sentinel", "sentinel alert"],
    ["admin", "admin change"],
    ["identity", "identity change"],
    ["policy", "policy change"],
    ["revocation.session", "revocation"],
    ["revocation.user", "revocation"],
    ["apps.deployed", "MCP server"],
    ["session.started", "session"],
    ["policy.activated", "policy change"],
    ["frob.nitz", "frob.nitz"],
    ["?", "?"],
  ])("says the short type %s as %s", (short, want) => {
    expect(typeWord(short)).toBe(want);
  });

  it("reads the short type the table cuts from the event type", () => {
    expect(typeWord(shortType("straza.audit.admin"))).toBe("admin change");
    expect(typeWord(shortType("straza.revocation.session"))).toBe("revocation");
  });
});

describe("the outcome words of a record", () => {
  it.each([
    ["pending", "waiting"],
    ["approved", "approved"],
    ["denied", "denied"],
    ["expired", "expired"],
    ["allow", "allowed"],
    ["deny", "denied"],
    ["approve", "needs approval"],
    ["", "none"],
  ])("says %s as %s", (effect, want) => {
    expect(effectWord(effect)).toBe(want);
  });

  it("says a search's decision as its outcome", () => {
    expect(searchLine("git", "deny", "alice", 200)).toBe("for “git”, outcome denied, by alice, newest 200 shown");
    expect(searchLine("", "allow", "", 0)).toBe("outcome allowed");
  });

  // shown is how many rows a search holds when it holds fewer than the
  // chain matches, a full window or a page the server cut, else 0.
  it.each<[string, number, string]>([
    ["no note for a search that holds every match", 0, "every record"],
    ["the full window", 200, "every record, newest 200 shown"],
    ["the rows of a page the server cut", 37, "every record, newest 37 shown"],
    ["a cut page of one row", 1, "every record, newest 1 shown"],
  ])("says %s", (_name, shown, want) => {
    expect(searchLine("", "", "", shown)).toBe(want);
  });

  it("counts a sentinel alert's evidence in records", () => {
    expect(sentinelWhat(9)).toBe("sentinel alert · 9 records of evidence");
    expect(sentinelWhat(1)).toBe("sentinel alert · 1 record of evidence");
  });
});

describe("csvOf", () => {
  it("writes the header, one line per row, and quotes a cell that carries a comma", () => {
    const lines = csvOf([ceRow(tool), ceRow(approval), ceRow(admin)]).split("\n");
    expect(lines[0]).toBe("seq,time,user,session,type,effect,what,reason");
    expect(lines[1]).toBe("4210,2026-09-12T10:45:01Z,joe-java-developer-agent," + SESSION + ",straza.audit.tool,deny,rm -rf ./build,Straza: destructive delete is refused for role dev");
    expect(lines[2]).toBe("4205,2026-09-12T10:31:45Z,joe-java-developer-agent,,straza.audit.approval,approved,joe-java-developer-agent's assign role in midpoint approved by judy (policy rule iga-writes),\"reviewed the target, fine\"");
    expect(lines[3]).toBe("4218,2026-09-12T10:51:07Z,alice,,straza.audit.admin,,user.unlock carol,");
  });

  it("writes the Who the server answers, which on an admin record is the actor and not the user it was about", () => {
    const assign = rec(4219, { type: "straza.audit.admin", time: "2026-09-12T10:52:00Z", data: { action: "roles.assign", user: USER_ID, role: "dev", actor: "midpoint" } }, { username: "midpoint" });
    expect(csvOf([ceRow(assign)]).split("\n")[1]).toBe("4219,2026-09-12T10:52:00Z,midpoint,,straza.audit.admin,,roles.assign,");
  });
});

// ACTIONS is every action the server writes on an admin, identity or
// policy record, from the events spec and the producers.
const ACTIONS = [
  "apps.install", "apps.remove", "apps.disable", "apps.enable", "apps.recheck", "apps.binding.create", "apps.binding.delete",
  "apps.secret.set", "apps.secret.remove", "apps.grant.remove", "api-token.create", "api-token.revoke",
  "roles.assign", "roles.unassign", "roles.create", "roles.delete", "roles.update", "roles.implication.create", "roles.implication.delete",
  "policy.create", "policy.update", "policy.delete", "policy.activate", "policy.deactivate",
  "signing-keys.create", "signing-keys.rotate", "signing-keys.promote", "signing-keys.retire",
  "draft.create", "draft.update", "draft.check", "draft.contact", "draft.publish", "draft.discard", "draft.expire",
  "sessions.bulk-revoke", "sessions.revoke", "user.create", "user.update", "user.lock", "user.unlock", "nhi-key.removed", "sink.replay",
  "nhi-key.set", "oauth.connect", "oauth.connect.refused", "attestation-hash.registered", "attestation-hash.removed",
  "user.killed", "user.reactivated", "user.lift.blocked",
  "session.start", "enroll", "renew", "breakglass.login", "approver-enroll", "approver-self-enroll-token", "approver-device-revoked",
  "enroll-token.create", "enroll-token.refused", "scim.refused", "admin.refused", "approver.enroll", "approver.revoke",
  "approver.allow", "approver.enroll.refused", "approver.revoke.refused", "approver-device-allowed", "approver.confirm-lost",
  "token.connect", "oauth.disconnect", "connection.agents", "identity.created", "identity.updated", "identity.deactivated", "policy.updated", "policies.tool-names",
  "revocation.session", "revocation.sessions", "revocation.user", "revocation.device", "revocation.lift",
  "device.revoke",
  "entra.group.create", "entra.group.update", "entra.group.delete", "entra.group.missing", "entra.group.recreate",
  "entra.read.stale", "entra.read.recovered", "entra.pass.held", "entra.pass.released",
  "entra.sponsor.unresolved", "entra.sponsor.resolved",
  "session.end", "proof", "device.enrolled", "device.key.reused", "apps.objects.list", "user.delete",
  "transcripts.read", "transcripts.list", "database.step-down",
];

describe("actionLabel", () => {
  it.each(ACTIONS)("reads %s in words, never as the dotted action", (action) => {
    const label = actionLabel(action);
    expect(label).not.toBe(action);
    expect(label).not.toMatch(/[a-z]\.[a-z]/);
    expect(label.charAt(0)).toBe(label.charAt(0).toUpperCase());
  });

  it.each([
    ["policy.delete", "Deleted a policy"],
    ["apps.binding.create", "Added an access row"],
    ["apps.binding.delete", "Removed an access row"],
    ["apps.install", "Published an MCP server"],
    ["apps.enable", "Enabled an MCP server"],
    ["apps.disable", "Paused an MCP server"],
    ["session.end", "Session ended"],
    ["proof", "Session proof"],
    ["device.enrolled", "Enrolled a machine"],
    ["device.key.reused", "Machine key used with an old counter"],
    ["apps.objects.list", "Read an MCP server's object list"],
    ["user.delete", "Deleted a user"],
    ["enroll", "Enrolled a machine"],
    ["policy.updated", "Made a new policy version live"],
    ["policies.tool-names", "Updated the harness tool names"],
    ["roles.implication.create", "Added a role to a business role"],
    ["roles.implication.delete", "Removed a role from a business role"],
    ["sink.replay", "Replayed an audit sink's undelivered events"],
    ["transcripts.read", "Read a recorded conversation"],
    ["transcripts.list", "Listed recorded conversations"],
    ["transcripts.export", "Recorded conversation: export"],
    ["database.step-down", "Took the database a migration back"],
    ["database.step-up", "Database: step up"],
    ["revocation.lift", "Lifted a user's lock"],
    ["user.create", "Created a user"],
    ["user.update", "Changed a user"],
    ["enroll-token.create", "Started enrolling an approver phone or browser"],
    ["enroll-token.refused", "Refused enrolling an approver phone or browser for someone"],
    ["scim.refused", "Refused an identity manager's SCIM write"],
    ["admin.refused", "Refused an admin change"],
    ["approver.enroll", "Enrolled an approver phone or browser"],
    ["approver.revoke", "Revoked an approver phone or browser"],
    ["approver.allow", "Allowed a new approver phone or browser"],
    ["approver-device-allowed", "Allowed a new approver phone or browser"],
    ["approver.enroll.refused", "Refused enrolling an approver phone or browser"],
    ["approver.revoke.refused", "Refused revoking an approver phone"],
    ["approver.confirm-lost", "A phone can no longer confirm new devices"],
    ["device.revoke", "Revoked a user's machine"],
    ["sessions.revoke", "Revoked a session"],
    ["nhi-key.set", "Registered an AI agent's key"],
    ["entra.group.missing", "Found a role's group deleted in Entra"],
    ["entra.pass.released", "Applied the held removals of a role's group in Entra"],
    ["entra.read.stale", "Could not read Entra"],
    ["entra.sponsor.unresolved", "Left an agent from Entra with no sponsor"],
    ["entra.sponsor.resolved", "Set the sponsor of an agent from Entra"],
    ["entra.group.renamed", "Entra: group renamed"],
    ["policy.frobnicate", "Policy: frobnicate"],
    ["roles.implication.re-rank", "Role: implication re rank"],
    ["policy.re_rank", "Policy: re rank"],
    ["apps.binding.create2", "MCP server: binding create2"],
    ["identity.suspended", "User: suspended"],
    ["frob-nitz.sparkle", "Frob nitz: sparkle"],
    ["published dev-guardrails v3", "published dev-guardrails v3"],
  ])("reads %s as %s, and never prints a dotted action raw", (value, want) => {
    expect(actionLabel(value)).toBe(want);
  });
});

describe("rowLabel", () => {
  const call = (type: string, data: Record<string, unknown>) => ceRow(rec(1, { type, time: "2026-09-12T10:45:01Z", data }));
  it.each([
    ["a hook call to the server policy", call("straza.audit.tool", { tool: "mcp.call", app: "policy", toolName: "delete", effect: "allow" }), "policy.delete"],
    ["a gateway call to the server draft", call("straza.audit.mcp", { app: "draft", toolName: "create", effect: "allow" }), "draft.create"],
    ["a gateway call to the server user", call("straza.audit.mcp", { app: "user", toolName: "get-profile", effect: "allow" }), "user.get-profile"],
    ["a shell command named like an action", call("straza.audit.tool", { tool: "shell.exec", command: "enroll", effect: "deny" }), "enroll"],
    ["an admin record", call("straza.audit.admin", { action: "policy.delete" }), "Deleted a policy"],
    ["a replay of a sink's events", call("straza.audit.admin", { action: "sink.replay", sink: "siem", replayed: 3, remaining: 0, stopped: "" }), "Replayed an audit sink's undelivered events"],
    ["a replay that failed", call("straza.audit.admin", { action: "sink.replay", sink: "siem", replayed: 37, outcome: "failed", reason: "no answer" }), "Replay of an audit sink's undelivered events failed"],
    ["another action that failed", call("straza.audit.admin", { action: "apps.objects.list", app: "ticketdesk", outcome: "failed" }), "Read an MCP server's object list"],
    ["a revocation with no action", call("straza.revocation.session", { session: "s-1" }), "Revoked a session"],
  ])("reads %s", (_, row, want) => {
    expect(rowLabel(row)).toBe(want);
  });
});

// ALLOW_ID is the CloudEvents id of the allow record a call's end follows.
const ALLOW_ID = "019a54d2-7e31-7c40-8d11-2a3b4c5d6f01";

// ended is the record strazad writes after a gateway call to a server ends:
// no effect, no reason and no arguments, and how the call ended.
const ended = (seq: number, extra: Record<string, unknown>) => rec(seq, {
  type: "straza.audit.mcp", time: "2026-11-29T10:00:01Z",
  data: { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", event: "tool.post", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", ruleId: "allow-billing-reads", setName: "finance", snapshot: "sha256:44f0be1c", call: ALLOW_ID, ...extra },
}, { username: "joe-java-developer-agent" });

// withheld is the tool.post deny record of a reply the gateway withheld:
// a deny with a reason and no outcome.
const WITHHELD_REASON = "Straza: the reply of the tool get_invoice on the MCP server billing-api was withheld, because it held the credential Straza injects for that server. The same call will be withheld again. Tell the user.";
const withheld = rec(5009, {
  type: "straza.audit.mcp", time: "2026-11-05T08:40:12Z",
  data: { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", event: "tool.post", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", arguments: "{\"invoice\":\"INV-20431\"}", effect: "deny", ruleId: "allow-billing-reads", setName: "finance", reason: WITHHELD_REASON, snapshot: "sha256:44f0be1c" },
}, { username: "joe-java-developer-agent" });

describe("a gateway record of how a call ended", () => {
  it.each([
    ["an ok call", ended(5001, { outcome: "ok", durationMs: 212 }), { what: "billing-api.get_invoice", outcome: "ok", duration: "212 ms", errorClass: "", effect: "", reason: "" }],
    ["a call that timed out", ended(5002, { outcome: "timeout", durationMs: 30000 }), { what: "billing-api.get_invoice", outcome: "timeout", duration: "30.0 s", errorClass: "", effect: "", reason: "" }],
    ["a failed call with its error class", ended(5003, { outcome: "error", durationMs: 48, errorClass: "credential_rejected" }), { what: "billing-api.get_invoice", outcome: "error", duration: "48 ms", errorClass: "credential_rejected", effect: "", reason: "" }],
    ["a REST API call with the status the API answered", ended(5007, { outcome: "tool_error", durationMs: 51, httpStatus: 404 }), { what: "billing-api.get_invoice", outcome: "tool_error", httpStatus: "404", duration: "51 ms", effect: "", reason: "" }],
    ["a withheld reply of the old shape, as before", withheld, { what: "billing-api.get_invoice · {\"invoice\":\"INV-20431\"}", outcome: "", duration: "", errorClass: "", effect: "deny", reason: WITHHELD_REASON }],
    ["a sign-in's outcome, which is not a call's end", rec(5004, { type: "straza.audit.authn", time: "2026-11-29T10:00:02Z", data: { action: "login", outcome: "failure", reason: "bad password" } }), { outcome: "", httpStatus: "", duration: "", errorClass: "", reason: "bad password" }],
    ["an object listing's outcome, which is not a call's end", rec(5005, { type: "straza.audit.admin", time: "2026-11-29T10:00:03Z", data: { action: "apps.objects.list", outcome: "ok", count: 4 } }), { outcome: "", duration: "", errorClass: "" }],
  ])("reads %s", (_, r, want) => {
    expect(ceRow(r)).toMatchObject(want);
  });

  it.each([
    ["an ok call", ended(5001, { outcome: "ok", durationMs: 212 }), { outcome: "ok", httpStatus: "", duration: "212 ms", errorClass: "", call: ALLOW_ID }],
    ["a failed call with its error class", ended(5003, { outcome: "error", durationMs: 48, errorClass: "rate_limited" }), { outcome: "error", httpStatus: "", duration: "48 ms", errorClass: "rate_limited", call: ALLOW_ID }],
    ["a record that carries no duration", ended(5006, { outcome: "unknown", errorClass: "no_answer" }), { outcome: "unknown", httpStatus: "", duration: "", errorClass: "no_answer", call: ALLOW_ID }],
    ["a REST API call the API answered", ended(5007, { outcome: "ok", durationMs: 96, httpStatus: 200 }), { outcome: "ok", httpStatus: "200", duration: "96 ms", errorClass: "", call: ALLOW_ID }],
    ["a REST API call the API rate limited", ended(5008, { outcome: "error", durationMs: 184, errorClass: "rate_limited", httpStatus: 429 }), { outcome: "error", httpStatus: "429", duration: "184 ms", errorClass: "rate_limited", call: ALLOW_ID }],
    ["a status that is not a number", ended(5010, { outcome: "ok", durationMs: 96, httpStatus: "200" }), { outcome: "ok", httpStatus: "", duration: "96 ms", errorClass: "", call: ALLOW_ID }],
    ["a withheld reply of the old shape", withheld, null],
    ["a decision", mcp, null],
    ["a sign-in's outcome", rec(5004, { type: "straza.audit.authn", data: { action: "login", outcome: "failure" } }), null],
  ])("gives the record sheet the facts of %s", (_, r, want) => {
    expect(callOutcomeOf(parseCE(r.ce))).toEqual(want);
  });

  it("is no decision, so it has no why", () => {
    expect(whyOf(parseCE(ended(5001, { outcome: "ok", durationMs: 212 }).ce))).toBeNull();
    expect(whyOf(parseCE(withheld.ce))?.outcome).toBe("Denied");
  });

  it.each([
    [0, "0 ms"],
    [212, "212 ms"],
    [9999, "9,999 ms"],
    [10000, "10.0 s"],
    [30000, "30.0 s"],
  ])("says a wait of %i ms as %s", (ms, want) => {
    expect(callDuration(ms)).toBe(want);
  });

  it.each([
    ["ok", "ok", "ok"],
    ["tool_error", "tool error", "warn"],
    ["error", "error", "danger"],
    ["timeout", "timeout", "warn"],
    ["unknown", "unknown", "warn"],
    ["frobbed", "frobbed", "plain"],
    ["constructor", "constructor", "plain"],
  ])("says the outcome %s as %s in the %s tone", (outcome, word, tone) => {
    expect(callOutcomeWord(outcome)).toBe(word);
    expect(callOutcomeTone(outcome)).toBe(tone);
  });

  it.each([
    ["answer_too_large", "answer too large"],
    ["no_answer", "no answer"],
    ["cancelled", "cancelled"],
    ["busy", "busy"],
    ["credential_rejected", "credential rejected"],
    ["rate_limited", "rate limited"],
    ["refused", "refused"],
    ["not_running", "not running"],
    ["rpc_error", "rpc error"],
    ["reply_withheld", "reply withheld"],
    ["upstream_failed", "upstream failed"],
  ])("says the error class %s as %s", (cls, want) => {
    expect(errorClassWord(cls)).toBe(want);
    expect(errorClassHelp(cls)).toBe("");
  });

  it.each([
    ["file_mismatch", "file differs", "What came was not the file that was checked, or it came in a form that Straza does not know."],
    ["upload_cut", "upload cut off", "The connection to the agent's machine broke, or Straza stopped."],
    ["upload_slow", "upload too slow", "Less than 1 MB came in a minute."],
    ["access_changed", "access changed", "The session, the role, the policy, the server, its credential or the approval no longer let the call run, or Straza could not check."],
  ])("says the error class %s of a broken upload as %s, with a help", (cls, want, help) => {
    expect(errorClassWord(cls)).toBe(want);
    expect(errorClassHelp(cls)).toBe(help);
  });

  it.each([
    ["two ok calls that read the same", [ended(5011, { outcome: "ok", durationMs: 212 }), ended(5010, { outcome: "ok", durationMs: 212 })], [2]],
    ["two waits from 10 s up that read the same", [ended(5011, { outcome: "timeout", durationMs: 30010 }), ended(5010, { outcome: "timeout", durationMs: 30040 })], [2]],
    ["two ok calls with different durations", [ended(5011, { outcome: "ok", durationMs: 212 }), ended(5010, { outcome: "ok", durationMs: 230 })], [undefined, undefined]],
    ["an ok call and a timeout", [ended(5011, { outcome: "ok", durationMs: 212 }), ended(5010, { outcome: "timeout", durationMs: 212 })], [undefined, undefined]],
    ["two errors with different classes", [ended(5011, { outcome: "error", durationMs: 48, errorClass: "busy" }), ended(5010, { outcome: "error", durationMs: 48, errorClass: "refused" })], [undefined, undefined]],
    ["a call's end beside its allow record", [ended(5011, { outcome: "ok", durationMs: 212 }), rec(5010, { type: "straza.audit.mcp", time: "2026-11-29T10:00:00Z", data: { session: SESSION, user: USER_ID, event: "tool.pre", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", effect: "allow", ruleId: "allow-billing-reads", setName: "finance" } }, { username: "joe-java-developer-agent" })], [undefined, undefined]],
  ])("on %s, folds only rows that read the same", (_, records, want) => {
    expect(foldAdjacent(records.map(ceRow), {}).map((r) => r.foldN)).toEqual(want);
  });
});

// allowed is the allow record of a gateway call under its CloudEvents id,
// the id the record of the call's end names in call.
const allowed = (seq: number, id: string, extra: Record<string, unknown> = {}) => rec(seq, {
  id, type: "straza.audit.mcp", time: "2026-11-29T10:00:00Z",
  data: { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", event: "tool.pre", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", effect: "allow", ruleId: "allow-billing-reads", setName: "finance", snapshot: "sha256:44f0be1c", ...extra },
}, { username: "joe-java-developer-agent" });

const OTHER_SESSION = "0199cf12-9999-7a3c-9d21-0b6e4f2a8c10";
const CALL = ["019a54d2-0001-7c40-8d11-2a3b4c5d6f01", "019a54d2-0002-7c40-8d11-2a3b4c5d6f01", "019a54d2-0003-7c40-8d11-2a3b4c5d6f01", "019a54d2-0004-7c40-8d11-2a3b4c5d6f01", "019a54d2-0005-7c40-8d11-2a3b4c5d6f01"];

// joined reads the rows the join leaves as each row's seq with the seq of
// the end it took over, 0 when it took over none, newest first.
const joined = (records: AuditRow[]) => joinCallEnds(records.map(ceRow)).map((r) => [r.seq, r.end ? r.end.seq : 0]);

describe("joinCallEnds", () => {
  it("reads the id of a record and the call an end names", () => {
    expect(ceRow(allowed(5001, CALL[0]))).toMatchObject({ id: CALL[0], call: "" });
    expect(ceRow(ended(5002, { call: CALL[0], outcome: "ok", durationMs: 212 }))).toMatchObject({ id: "", call: CALL[0] });
    expect(ceRow(tool)).toMatchObject({ id: "", call: "" });
  });

  it.each<[string, AuditRow[], number[][]]>([
    ["an ok end beside its allow row", [ended(5002, { call: CALL[0], outcome: "ok", durationMs: 212 }), allowed(5001, CALL[0])], [[5001, 5002]]],
    ["an ok end far from its allow row", [ended(5009, { call: CALL[0], outcome: "ok", durationMs: 212 }), tool, allowed(5001, CALL[0])], [[4210, 0], [5001, 5009]]],
    ["a tool error", [ended(5002, { call: CALL[0], outcome: "tool_error", durationMs: 212 }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["an error", [ended(5002, { call: CALL[0], outcome: "error", durationMs: 48, errorClass: "credential_rejected" }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["a timeout", [ended(5002, { call: CALL[0], outcome: "timeout", durationMs: 30000 }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["an unknown end", [ended(5002, { call: CALL[0], outcome: "unknown", durationMs: 10, errorClass: "no_answer" }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["an ok end whose allow row is not loaded", [ended(5002, { call: CALL[1], outcome: "ok", durationMs: 212 }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["an ok end that names no call", [ended(5002, { call: undefined, outcome: "ok", durationMs: 212 }), allowed(5001, CALL[0])], [[5002, 0], [5001, 0]]],
    ["an ok end that names a refusal", [ended(5002, { call: CALL[0], outcome: "ok", durationMs: 212 }), allowed(5001, CALL[0], { effect: "deny", reason: "no access row admits it" })], [[5002, 0], [5001, 0]]],
    [
      "two sessions whose calls interleave, joined by the call id and never by the row beside",
      [
        ended(5004, { session: OTHER_SESSION, call: CALL[1], outcome: "ok", durationMs: 30 }),
        ended(5003, { call: CALL[0], outcome: "ok", durationMs: 20 }),
        allowed(5002, CALL[1], { session: OTHER_SESSION }),
        allowed(5001, CALL[0]),
      ],
      [[5002, 5004], [5001, 5003]],
    ],
    [
      "an ok end of another session beside an allow row, whose own allow row is not loaded",
      [ended(5002, { session: OTHER_SESSION, call: CALL[1], outcome: "ok", durationMs: 30 }), allowed(5001, CALL[0])],
      [[5002, 0], [5001, 0]],
    ],
    ["an outcome filter that leaves only allow rows", [allowed(5003, CALL[1]), allowed(5001, CALL[0])], [[5003, 0], [5001, 0]]],
    ["an outcome filter that leaves only ends", [ended(5004, { call: CALL[1], outcome: "ok", durationMs: 30 }), ended(5002, { call: CALL[0], outcome: "ok", durationMs: 20 })], [[5004, 0], [5002, 0]]],
  ])("on %s, gives an allow row only the ok end its call names", (_, records, want) => {
    expect(joined(records)).toEqual(want);
  });

  it("leaves the allow row's own facts and the end's duration where they were", () => {
    const [row] = joinCallEnds([ended(5002, { call: CALL[0], outcome: "ok", durationMs: 212 }), allowed(5001, CALL[0])].map(ceRow));
    expect(row).toMatchObject({ seq: 5001, effect: "allow", outcome: "", duration: "", errorClass: "" });
    expect(row.end).toMatchObject({ seq: 5002, outcome: "ok", duration: "212 ms" });
  });

  it("answers the rows it was handed when nothing joins", () => {
    const rows = [allowed(5003, CALL[1]), allowed(5001, CALL[0])].map(ceRow);
    expect(joinCallEnds(rows)).toBe(rows);
  });

  // calls is each call as its allow record and its end, in the order the
  // chain wrote them, read newest first the way the table lists them.
  const calls = (ends: Record<string, unknown>[]) =>
    ends.flatMap((end, i) => [allowed(6001 + 2 * i, CALL[i]), ended(6002 + 2 * i, { call: CALL[i], ...end })]).reverse().map(ceRow);

  // folds reads the folded rows as each row's seq, its count and the
  // duration of the end it took over.
  const folds = (rows: Row[], open: Record<number, boolean> = {}) => foldAdjacent(joinCallEnds(rows), open).map((r) => [r.seq, r.foldN ?? 1, r.end ? r.end.duration : ""]);

  it.each<[string, Record<string, unknown>[], (string | number)[][]]>([
    [
      "five identical calls that worked, into one row with the newest call's duration",
      [{ outcome: "ok", durationMs: 42 }, { outcome: "ok", durationMs: 0 }, { outcome: "ok", durationMs: 1 }, { outcome: "ok", durationMs: 4 }, { outcome: "ok", durationMs: 2 }],
      [[6009, 5, "2 ms"]],
    ],
    ["two calls with different durations", [{ outcome: "ok", durationMs: 212 }, { outcome: "ok", durationMs: 230 }], [[6003, 2, "230 ms"]]],
    [
      "a call whose end failed after two that worked, beside its fold",
      [{ outcome: "ok", durationMs: 42 }, { outcome: "ok", durationMs: 4 }, { outcome: "error", durationMs: 66, errorClass: "credential_rejected" }],
      [[6006, 1, ""], [6005, 3, ""]],
    ],
    [
      "a call whose end failed between calls that worked",
      [{ outcome: "ok", durationMs: 42 }, { outcome: "timeout", durationMs: 30000 }, { outcome: "ok", durationMs: 4 }, { outcome: "ok", durationMs: 2 }],
      [[6007, 2, "2 ms"], [6004, 1, ""], [6003, 2, ""]],
    ],
  ])("folds %s", (_, ends, want) => {
    expect(folds(calls(ends))).toEqual(want);
  });

  it("shows each call of an open fold with its own duration", () => {
    const rows = calls([{ outcome: "ok", durationMs: 42 }, { outcome: "ok", durationMs: 0 }, { outcome: "ok", durationMs: 1 }]);
    expect(folds(rows, { 6005: true })).toEqual([[6005, 3, "1 ms"], [6003, 1, "0 ms"], [6001, 1, "42 ms"]]);
  });
});

describe("the object a gateway record names", () => {
  const call = (object: Record<string, unknown> | undefined, extra: Record<string, unknown> = {}) =>
    rec(1, { type: "straza.audit.mcp", time: "2026-10-19T10:45:01Z", data: { app: "ghapp", toolName: "pr_create", effect: "allow", ...extra, ...(object ? { object } : {}) } });

  it.each([
    ["a listed repo after the tool", call({ type: "repo", reach: "argument", value: "Strazahq/pay-api", id: "9012332" }, { arguments: "{\"repo\":\"Strazahq/pay-api\"}" }), "ghapp.pr_create on Strazahq/pay-api · {\"repo\":\"Strazahq/pay-api\"}"],
    ["a refused call on a repo the list does not hold", call({ type: "repo", reach: "argument", value: "Strazahq/old" }, { effect: "deny" }), "ghapp.pr_create on Strazahq/old"],
    ["a call that names no repo as before", call({ type: "repo", reach: "credential" }), "ghapp.pr_create"],
    ["a record from before the field as before", call(undefined), "ghapp.pr_create"],
  ])("reads %s", (_, r, want) => {
    expect(ceRow(r).what).toBe(want);
  });

  it("reads the type, the value, the id and a cut value's hash for the record sheet", () => {
    expect(objectOf(parseCE(call({ type: "repo", reach: "argument", value: "Strazahq/pay-api", id: "9012332" }).ce))).toEqual({ type: "repo", value: "Strazahq/pay-api", id: "9012332", sha256: "" });
    expect(objectOf(parseCE(call({ type: "repo", reach: "argument", value: "a".repeat(512), valueTruncated: true, valueSha256: "0f1e2d3c4b5a69788796a5b4c3d2e1f0" }).ce))).toEqual({ type: "repo", value: "a".repeat(512), id: "", sha256: "0f1e2d3c4b5a69788796a5b4c3d2e1f0" });
    expect(objectOf(parseCE(call({ type: "repo", reach: "credential" }).ce))).toBeNull();
    expect(objectOf(parseCE(call(undefined).ce))).toBeNull();
  });
});

// The records below are one of each kind the Audit table names, read the way
// the table reads them.
const AUTHN = "straza.audit.authn", ADMIN = "straza.audit.admin", IDENTITY = "straza.audit.identity", GATEWAY = "straza.audit.mcp", HOOK = "straza.audit.tool";
const at = (type: string, data: Record<string, unknown>, extra: Partial<AuditRow> = {}) => ceRow(rec(7001, { type, time: "2026-11-29T09:51:07Z", data }, extra));

const LOGIN_OK = at(AUTHN, { action: "login", outcome: "success", user: "sam-sre-agent", userId: USER_ID, via: "id-token" }, { username: "sam-sre-agent" });
const LOGIN_FAILED = at(AUTHN, { action: "login", outcome: "failure", reason: "session token rejected", via: "session-token" });
const EMERGENCY = at(AUTHN, { action: "login", outcome: "success", user: "break-glass", userId: USER_ID, via: "password", sourceIp: "203.0.113.7" });
const LOGIN_BARE = at(AUTHN, { action: "login", via: "id-token" });
const PROOF_OK = at(AUTHN, { action: "proof", outcome: "success", userId: USER_ID });
const PROOF_FAILED = at(AUTHN, { action: "proof", outcome: "failure", reason: "the DPoP proof was replayed", userId: USER_ID });
const sessionEnd = (outcome: string) => at(AUTHN, { action: "session.end", outcome, reason: "revoked by session owner (logout)", userId: USER_ID }, { username: "alice" });
const DROPPED = at(HOOK, { event: "audit.dropped", dropEvents: 2, droppedRecords: 2, reason: "The Straza background service on this machine lost 2 audit records of this user before they reached strazad.", user: USER_ID }, { username: "ci-agent" });
const UPLOAD_REFUSED = at(HOOK, { event: "audit.refused", namedSession: "0197f0aa-2222-7abc-9def-000000000002", refusedRecords: 2, reason: "strazad refused these records because the session they name belongs to another user. The client has deleted them, so this record is their only trace.", user: USER_ID }, { username: "ci-agent" });
const adminAt = (data: Record<string, unknown>, extra: Partial<AuditRow> = { username: "alice" }) => at(ADMIN, { actor: "alice", actorVia: "session", ...data }, extra);
const byServer = (data: Record<string, unknown>, extra: Partial<AuditRow> = {}) => at(ADMIN, data, extra);
// example is a record of the events spec, with data laid over its own.
const example = (name: string, data: Record<string, unknown> = {}) => {
  const ce = JSON.parse(readFileSync(fileURLToPath(new URL("../../../../spec/events/examples/" + name + ".json", import.meta.url)), "utf8")) as { data: Record<string, unknown> };
  return ceRow(rec(7003, { ...ce, data: { ...ce.data, ...data } }, { username: String(ce.data.actor) }));
};
const identityAt = (data: Record<string, unknown>, extra: Partial<AuditRow> = { username: "ci-agent" }) => at(IDENTITY, data, extra);
const served = (event: string, data: Record<string, unknown>) => at(GATEWAY, { event, tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", user: USER_ID, ...data }, { username: "ci-agent" });
const VIEW_READ = served("resources.read", { app: "dashboards", uri: "ui://dashboards/weekly", reason: "view served" });
const REQUEST = at(GATEWAY, { event: "request", tool: "", toolName: "", setName: "", app: "notes", effect: "deny", ruleId: "revoked", reason: "Straza: this session was revoked." }, { username: "ci-agent" });
const endOf = (outcome: string) => ceRow(ended(7002, { outcome, durationMs: 12, errorClass: outcome === "error" ? "upstream_failed" : undefined }));

describe("the type, label and outcome of a record that decided nothing", () => {
  it.each<[string, Row, string]>([
    ["a sign-in", LOGIN_OK, "sign-in"],
    ["a failed sign-in", LOGIN_FAILED, "sign-in"],
    ["a session's end", sessionEnd("idle-closed"), "session"],
    ["a session proof", PROOF_FAILED, "session"],
    ["a client's lost records", DROPPED, "audit loss"],
    ["uploaded records that strazad refused", UPLOAD_REFUSED, "audit loss"],
    ["a hook call", ceRow(tool), "tool call"],
    ["a person's prompt", at("straza.audit.prompt", { mode: "redact" }), "prompt"],
    ["a subagent's task", at("straza.audit.prompt", { mode: "redact", agentType: "researcher", agentId: "a1" }), "task"],
    ["a subagent's reply", at("straza.audit.reply", { mode: "redact", agentType: "researcher", agentId: "a1" }), "reply"],
    ["a refused gateway request", REQUEST, "MCP call"],
    ["an admin change", ceRow(admin), "admin change"],
  ])("says the type of %s as %s", (_, row, want) => {
    expect(rowType(row)).toBe(want);
  });

  it.each<[string, Row, string]>([
    ["a sign-in that worked", LOGIN_OK, "Signed in"],
    ["a sign-in that failed", LOGIN_FAILED, "Sign-in failed"],
    ["an emergency sign-in", EMERGENCY, "Signed in with emergency access"],
    ["a sign-in with no outcome", LOGIN_BARE, "Sign-in"],
    ["a session's end", sessionEnd("idle-closed"), "Session ended"],
    ["a session proof", PROOF_FAILED, "Session proof"],
    ["a machine enrolled", identityAt({ action: "device.enrolled", custody: "account", device: "0198b2c1-dddd-7f00-8e12-3c4d5e6f7a80", signIn: "browser", user: USER_ID }), "Enrolled a machine"],
    ["a machine key used again", identityAt({ action: "device.key.reused", counter: 4, storedCounter: 7, device: "0198b2c1-dddd-7f00-8e12-3c4d5e6f7a80", user: USER_ID, reason: "check-in counter at or below the last one accepted" }), "Machine key used with an old counter"],
    ["an object listing", byServer({ action: "apps.objects.list", app: "objects-demo", count: 10, outcome: "ok", tool: "repo_list", type: "repo" }), "Read an MCP server's object list"],
    ["a user deleted", adminAt({ action: "user.delete", username: "old-agent", user: USER_ID }), "Deleted a user"],
    ["a new device allowed on a phone", example("valid-audit-admin-approver-allow"), "Allowed a new approver phone or browser"],
    ["a new device denied on a phone", example("valid-audit-admin-approver-allow", { decision: "deny", reason: "denied on the person's phone" }), "Denied a new approver phone or browser"],
    ["an enrollment refused for the waiting place", example("valid-audit-admin-approver-enroll-refused"), "Refused enrolling an approver phone or browser"],
    ["a phone's removal refused on the self-service page", example("valid-audit-admin-approver-revoke-refused"), "Refused revoking an approver phone"],
    ["a phone that went back to an older app", adminAt({ action: "approver.confirm-lost", name: "Pixel 8", platform: "android", previousAppBuild: 39, appBuild: 38, user: USER_ID, reason: "the phone reports an app that cannot confirm a device" }), "A phone can no longer confirm new devices"],
    ["a code refused to an admin who asked for someone", example("valid-audit-admin-enroll-token-refused"), "Refused enrolling an approver phone or browser for someone"],
    ["a code refused to an admin who named nobody", adminAt({ action: "enroll-token.refused", actorId: USER_ID, reason: "only the person enrolls their own approver phone or browser" }), "Refused enrolling an approver phone or browser for someone"],
    ["a code refused to the person who asked for their own", adminAt({ action: "enroll-token.refused", actorId: USER_ID, user: USER_ID, target: USER_ID, reason: "another device waits to be allowed" }), "Refused enrolling an approver phone or browser"],
    ["a server published", adminAt({ action: "apps.install", app: "notes", update: false }), "Published an MCP server"],
    ["a server updated", adminAt({ action: "apps.install", app: "notes", update: true }), "Updated an MCP server"],
    ["a server paused", adminAt({ action: "apps.disable", app: "notes" }), "Paused an MCP server"],
    ["a server enabled", adminAt({ action: "apps.enable", app: "notes" }), "Enabled an MCP server"],
    ["an access row added", adminAt({ action: "apps.binding.create", app: "notes", role: "notes-tools" }), "Added an access row"],
    ["an access row removed", adminAt({ action: "apps.binding.delete", app: "notes", role: "notes-tools" }), "Removed an access row"],
    ["a view read", VIEW_READ, "view read"],
    ["a view list read", served("resources.list", { app: "midpoint", count: 4, reason: "views served" }), "view list read"],
    ["a tool list read, as before", served("tools.list", { app: "", count: 47, reason: "catalog served" }), "tool list read"],
    ["a refused request", REQUEST, "request"],
    ["a client's lost records", DROPPED, "Audit records lost"],
    ["uploaded records that strazad refused", UPLOAD_REFUSED, "Audit records lost"],
    ["a gateway call, as before", ceRow(mcp), "midpoint.assign_role · {\"role\":\"sre\"}"],
    ["an admin record of free text, as before", ceRow(admin), "user.unlock carol"],
  ])("labels %s as %s", (_, row, want) => {
    expect(rowLabel(row)).toBe(want);
  });

  it.each<[string, Row, { word: string; tone: string } | null]>([
    ["a sign-in that worked", LOGIN_OK, { word: "ok", tone: "ok" }],
    ["a sign-in that failed", LOGIN_FAILED, { word: "failed", tone: "danger" }],
    ["a sign-in with no outcome", LOGIN_BARE, null],
    ["a sign-in with an outcome this console does not know", at(AUTHN, { action: "login", outcome: "pending" }), { word: "pending", tone: "plain" }],
    ["a session proof that worked", PROOF_OK, { word: "ok", tone: "ok" }],
    ["a session proof that failed", PROOF_FAILED, { word: "failed", tone: "danger" }],
    ["a session closed idle", sessionEnd("idle-closed"), { word: "idle", tone: "plain" }],
    ["a session closed at its lifetime", sessionEnd("lifetime-closed"), { word: "lifetime", tone: "plain" }],
    ["a session its owner ended", sessionEnd("revoked-self"), { word: "signed out", tone: "plain" }],
    ["a session an admin revoked", sessionEnd("revoked-admin"), { word: "revoked", tone: "plain" }],
    ["a session a reused key ended", sessionEnd("revoked-key-reuse"), { word: "key reused", tone: "plain" }],
    ["a session end this console does not know", sessionEnd("parked"), { word: "parked", tone: "plain" }],
    ["a session end named like a property", sessionEnd("constructor"), { word: "constructor", tone: "plain" }],
    ["a refused SCIM write", byServer({ action: "scim.refused", actor: "midpoint", httpStatus: 403, reason: "Straza did not accept this agent." }, { username: "midpoint" }), { word: "refused", tone: "danger" }],
    ["a refused admin change", adminAt({ action: "admin.refused", httpStatus: 403, reason: "the break-glass admin cannot be locked (lockout guarantee)" }), { word: "refused", tone: "danger" }],
    ["a refused enroll token", adminAt({ action: "enroll-token.refused", reason: "an approver phone is enrolled by its own person" }), { word: "refused", tone: "danger" }],
    ["an enrollment refused for the waiting place", example("valid-audit-admin-approver-enroll-refused"), { word: "refused", tone: "danger" }],
    ["a phone's removal refused on the self-service page", example("valid-audit-admin-approver-revoke-refused"), { word: "refused", tone: "danger" }],
    ["a new device allowed on a phone", example("valid-audit-admin-approver-allow"), null],
    ["an object listing that worked", byServer({ action: "apps.objects.list", app: "objects-demo", outcome: "ok" }), { word: "ok", tone: "ok" }],
    ["an object listing that failed", byServer({ action: "apps.objects.list", app: "objects-demo", outcome: "failed", reason: "the tool repo_list answered no list" }), { word: "failed", tone: "danger" }],
    ["a contact the server answered", adminAt({ action: "draft.contact", draft: "41", app: "notes", outcome: "answered", tools: 5 }), { word: "answered", tone: "ok" }],
    ["a contact that failed", adminAt({ action: "draft.contact", draft: "41", app: "notes", outcome: "failed", tools: 0 }), { word: "failed", tone: "danger" }],
    ["a contact Straza refused", adminAt({ action: "draft.contact", draft: "41", app: "notes", outcome: "refused", tools: 0 }), { word: "refused", tone: "danger" }],
    ["a change to a user", adminAt({ action: "user.update", changed: ["sponsor"], user: USER_ID }), null],
    ["a user cut off", identityAt({ action: "user.killed", origin: "admin", reason: "user disabled by admin", user: USER_ID }), null],
    ["a client's lost records", DROPPED, null],
    ["uploaded records that strazad refused", UPLOAD_REFUSED, null],
    ["a prompt", ceRow(prompt), null],
  ])("draws the outcome of %s", (_, row, want) => {
    expect(recordOutcome(row)).toEqual(want);
  });

  it.each<[string, Row, boolean]>([
    ["a prompt", ceRow(prompt), true],
    ["an admin change", adminAt({ action: "user.update", changed: ["sponsor"], user: USER_ID }), true],
    ["a sign-in that worked", LOGIN_OK, true],
    ["a session's end", sessionEnd("revoked-admin"), true],
    ["a user reactivated", identityAt({ action: "user.reactivated", origin: "admin", user: USER_ID }), true],
    ["an object listing that failed, which the design leaves muted", byServer({ action: "apps.objects.list", outcome: "failed" }), true],
    ["a call's end that went ok", endOf("ok"), true],
    ["a sign-in that failed", LOGIN_FAILED, false],
    ["an emergency sign-in", EMERGENCY, false],
    ["a session proof that failed", PROOF_FAILED, false],
    ["a refused SCIM write", byServer({ action: "scim.refused", actor: "midpoint" }, { username: "midpoint" }), false],
    ["a refused admin change", adminAt({ action: "admin.refused" }), false],
    ["a refused enroll token", adminAt({ action: "enroll-token.refused" }), false],
    ["an enrollment refused for the waiting place", example("valid-audit-admin-approver-enroll-refused"), false],
    ["a phone's removal refused on the self-service page", example("valid-audit-admin-approver-revoke-refused"), false],
    ["a new device allowed on a phone", example("valid-audit-admin-approver-allow"), true],
    ["a user cut off", identityAt({ action: "user.killed", origin: "admin", user: USER_ID }), false],
    ["a machine key used again", identityAt({ action: "device.key.reused", user: USER_ID }), false],
    ["a client's lost records", DROPPED, false],
    ["uploaded records that strazad refused", UPLOAD_REFUSED, false],
    ["a call's end that failed", endOf("error"), false],
    ["a call's end that timed out", endOf("timeout"), false],
    ["a decision", ceRow(tool), false],
    ["a sentinel verdict", ceRow(sentinel), false],
  ])("sets %s back in the muted tone: %s", (_, row, want) => {
    expect(quiet(row)).toBe(want);
  });

  it("reads a sentinel's warn as a warning", () => {
    const warn = ceRow(rec(4212, { type: "straza.audit.sentinel", time: "2026-09-12T10:45:30Z", data: { session: SESSION, detector: "denyBurst", severity: "warn", evidence: [1, 2], reason: "5 refusals in 60 s in one session" } }));
    expect(warn.severity).toBe("warning");
    expect(sevTone(warn.severity)).toBe("warn");
  });
});

describe("the names an action names", () => {
  it.each<[string, Row, string[], string]>([
    ["a server published", adminAt({ action: "apps.install", app: "notes", draft: "206", update: false }), ["notes"], ""],
    ["an access row added", adminAt({ action: "apps.binding.create", app: "notes", draft: "208", role: "notes-tools" }), ["notes"], ""],
    ["an object listing", byServer({ action: "apps.objects.list", app: "objects-demo", count: 10 }), ["objects-demo"], ""],
    ["a role assigned to someone else", adminAt({ action: "roles.assign", role: "notes-tools", user: USER_ID }, { username: "alice", about: "ci-agent" }), ["notes-tools", "ci-agent"], ""],
    ["a role removed from someone else", adminAt({ action: "roles.unassign", role: "demo-tools-readers", user: USER_ID }, { username: "rolepush-scim", about: "ci-agent" }), ["demo-tools-readers", "ci-agent"], ""],
    ["a role Entra assigned, whose user is Who", byServer({ action: "roles.assign", origin: "entra", role: "invoice-tools", user: USER_ID }, { username: "release-notes-agent" }), ["invoice-tools"], ""],
    ["a role created", adminAt({ action: "roles.create", draft: "208", role: "notes-tools", server: "notes" }), ["notes-tools"], ""],
    ["a role changed", adminAt({ action: "roles.update", draft: "100", role: "demo-tools-ptest" }), ["demo-tools-ptest"], ""],
    ["a role deleted", adminAt({ action: "roles.delete", draft: "216", role: "notes-admin" }), ["notes-admin"], ""],
    ["a role added to a business role", adminAt({ action: "roles.implication.create", draft: "108", role: "auditor", implies: "demo-tools-readers" }), ["auditor", "demo-tools-readers"], ""],
    ["a policy turned on", adminAt({ action: "policy.activate", draft: "210", name: "ocfire-hold" }), ["ocfire-hold"], ""],
    ["a draft discarded", adminAt({ action: "draft.discard", draft: "132", revision: 2 }), ["draft 132"], ""],
    ["a draft checked by the server", byServer({ action: "draft.check", draft: "132", revision: 2 }), ["draft 132"], ""],
    ["a user changed by midpoint", byServer({ action: "user.update", actor: "midpoint", changed: ["username"], user: USER_ID, username: "entra-lab-agent" }, { username: "midpoint", about: "straza agents" }), ["straza agents"], ""],
    ["a user Entra changed, who is Who", byServer({ action: "user.update", changed: ["sponsor"], origin: "entra", user: USER_ID, username: "straza agents" }, { username: "straza agents" }), [], ""],
    ["a user created, who no longer resolves", byServer({ action: "user.create", actor: "scim-agent", origin: "scim", user: USER_ID, username: "old-agent" }, { username: "scim-agent" }), ["old-agent"], ""],
    ["a user locked, which names the user by id only", adminAt({ action: "user.lock", origin: "admin", target: USER_ID, reason: "SOC hold" }), [], ""],
    ["a user cut off, who is Who", identityAt({ action: "user.killed", origin: "admin", user: USER_ID }), [], ""],
    ["an admin API token created", adminAt({ action: "api-token.create", id: "a8ecc872", name: "scim-agent", scope: "scim:read,scim:write" }), ["scim-agent"], ""],
    ["an admin API token revoked, which names it by id only", adminAt({ action: "api-token.revoke", id: "a8ecc872" }), [], ""],
    ["a signing key rotated", adminAt({ action: "signing-keys.rotate", kid: "ddc8700b", purpose: "session" }), ["session"], ""],
    ["a role's group changed in Entra", byServer({ action: "entra.group.update", group: "28685fdb", role: "demo-tools-ptest" }), ["demo-tools-ptest"], ""],
    ["held removals of a role's group", byServer({ action: "entra.pass.held", role: "finance-readers" }), ["finance-readers"], ""],
    ["a role's group deleted in Entra, which names the role by id only", byServer({ action: "entra.group.delete", group: "123009ca", roleId: "01a1fe12" }), [], ""],
    ["a tool list read on every server", served("tools.list", { app: "", count: 47, reason: "catalog served" }), [], "47 tools"],
    ["a tool list read on one server", served("tools.list", { app: "midpoint", count: 26, reason: "catalog served" }), ["midpoint"], "26 tools"],
    ["a tool list of one tool", served("tools.list", { app: "objects-demo", count: 1, reason: "catalog served" }), ["objects-demo"], "1 tool"],
    ["a view list read on one server", served("resources.list", { app: "midpoint", count: 4, reason: "views served" }), ["midpoint"], "4 views"],
    ["a view list of one view", served("resources.list", { app: "views-demo", count: 1, reason: "views served" }), ["views-demo"], "1 view"],
    ["a view read", VIEW_READ, ["ui://dashboards/weekly"], ""],
    ["a gateway call", ceRow(mcp), [], ""],
    ["a sign-in", LOGIN_OK, [], ""],
    ["a session revoked, which the design names nothing of", adminAt({ action: "sessions.revoke", target: "01a219ba", user: USER_ID }, { username: "alice", about: "ci-agent" }), [], ""],
  ])("names %s", (_, row, names, count) => {
    expect(actionNames(row)).toEqual({ names, count });
  });

  it.each<[string, Row[], (number | undefined)[]]>([
    ["two tool lists of different servers", [served("tools.list", { app: "midpoint", count: 26, reason: "catalog served" }), served("tools.list", { app: "objects-demo", count: 26, reason: "catalog served" })], [undefined, undefined]],
    ["two tool lists of one server with different counts", [served("tools.list", { app: "midpoint", count: 26, reason: "catalog served" }), served("tools.list", { app: "midpoint", count: 25, reason: "catalog served" })], [2]],
    ["two tool lists of every server", [served("tools.list", { app: "", count: 47, reason: "catalog served" }), served("tools.list", { app: "", count: 47, reason: "catalog served" })], [2]],
    ["two view lists of different servers", [served("resources.list", { app: "midpoint", count: 4, reason: "views served" }), served("resources.list", { app: "views-demo", count: 4, reason: "views served" })], [undefined, undefined]],
    ["two reads of different views", [VIEW_READ, served("resources.read", { app: "dashboards", uri: "ui://dashboards/daily", reason: "view served" })], [undefined, undefined]],
    ["two reads of one view", [VIEW_READ, VIEW_READ], [2]],
  ])("folds %s only when the server or the view is the same", (_, records, want) => {
    const rows = records.map((r, i) => ({ ...r, seq: 7002 - i }));
    expect(foldAdjacent(rows, {}).map((r) => r.foldN)).toEqual(want);
  });
});

describe("Who and Reason of a record", () => {
  it.each<[string, Row, string]>([
    ["a failed read of Entra", byServer({ action: "entra.read.stale", reason: "Straza got no answer from graph.microsoft.com." }), "Entra"],
    ["a role's group created in Entra", byServer({ action: "entra.group.create", group: "123009ca", role: "lf-offpath2-tmp" }), "Entra"],
    ["an agent Entra lists no sponsor for, which keeps the agent as Who", byServer({ action: "entra.sponsor.unresolved", state: "none", user: USER_ID, username: "entra-agent" }, { username: "entra-agent" }), ""],
    ["an agent whose sponsor Entra set, which keeps the agent as Who", byServer({ action: "entra.sponsor.resolved", sponsor: "ben@example.com", user: USER_ID }, { username: "build-agent" }), ""],
    ["an Entra action a person ran", adminAt({ action: "entra.group.recreate", role: "finance-readers" }), ""],
    ["a user Entra changed, which is no Entra action", byServer({ action: "user.update", origin: "entra", user: USER_ID }, { username: "straza agents" }), ""],
    ["a sign-in", LOGIN_OK, ""],
  ])("names who acted on %s as %s", (_, row, want) => {
    expect(systemActor(row)).toBe(want);
  });

  it.each<[string, Row, string]>([
    ["a tool list read", served("tools.list", { app: "", count: 47, reason: "catalog served" }), ""],
    ["a view list read", served("resources.list", { app: "midpoint", count: 4, reason: "views served" }), ""],
    ["a view read", VIEW_READ, ""],
    ["a refused view read", at(GATEWAY, { event: "resources.read", app: "dashboards", uri: "ui://dashboards/weekly", effect: "deny", reason: "Straza: no role of yours reaches this view." }), "Straza: no role of yours reaches this view."],
    ["a tool list read with words of its own", served("tools.list", { app: "", count: 0, reason: "no server is running" }), "no server is running"],
    ["a call allowed by role access", ceRow(rec(7003, { type: GATEWAY, time: "2026-11-29T09:51:07Z", data: { event: "tool.pre", app: "notes", toolName: "echo", effect: "allow", reason: "catalog served" } })), "catalog served"],
  ])("prints the reason of %s as %s", (_, row, want) => {
    expect(shownReason(row)).toBe(want);
  });

  it("keeps the server's words in the export", () => {
    expect(csvOf([served("tools.list", { app: "", count: 47, reason: "catalog served" })]).split("\n")[1]).toContain(",allow,tool list read,catalog served");
  });
});
