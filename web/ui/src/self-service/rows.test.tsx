import { describe, expect, it } from "vitest";
import { callOf, decidersOf, kindOf, phaseOf } from "@/lib/approval-model";
import { type ApproverRow, decidable, summaryString, toSelfRow } from "./rows";

const base: ApproverRow = {
  id: "apr_1", created_at: "2026-09-14T14:29:00Z", expires_at: "2026-09-14T14:31:00Z",
  requester: { username: "joe-java-developer-agent", kind: "nhi" },
  origin: { actor: "agent_session" }, session_id: "ses_4b1e", harness: "claude-code",
  rule_id: "get-sum-showcase", set_name: "dev-guardrails",
  summary: { tool: "mcp.call", app: "demo-tools", tool_name: "get-sum" },
  justification: "Summing the two build durations.", challenge: "nonce",
  approver_users: ["alice"], args_preview: '{"a":2,"b":40}', argv_hash_prefix: "9f3a1c2e", binding_scope: "argv",
};

describe("toSelfRow", () => {
  it("maps a decidable MCP row onto the console's record", () => {
    const r = toSelfRow(base);
    expect(r.state).toBe("pending");
    expect(r.username).toBe("joe-java-developer-agent");
    expect(r.summary).toBe("mcp.call demo-tools:get-sum");
    expect(callOf(r.summary)).toEqual({ where: "demo-tools", call: "get-sum", whereKind: "server" });
    expect(r.lane).toBe("gateway");
    expect(decidersOf(r)).toEqual({ users: ["alice"], roles: [], kind: "sponsor" });
    expect(kindOf(r)).toBe("hold");
    expect(phaseOf(r)).toBe("waiting");
    expect(r.session).toBe("ses_4b1e");
    expect(r.challenge).toBe("nonce");
    expect(decidable(r)).toBe(true);
    expect(r.requesterKind).toBe("nhi");
  });

  it("reads a hook call's command from the preview and a bare kind as itself", () => {
    expect(summaryString({ summary: { tool: "shell.exec" }, args_preview: "terraform apply\n--auto-approve" })).toBe("shell.exec: terraform apply ↵ --auto-approve");
    expect(summaryString({ summary: { tool: "file.read" } })).toBe("file.read");
    const r = toSelfRow({ ...base, summary: { tool: "shell.exec" }, args_preview: "printf x", challenge: undefined, approver_users: undefined, approver_roles: ["sec-approvers"] });
    expect(r.lane).toBe("hook");
    expect(callOf(r.summary)).toEqual({ where: "shell", call: "printf x", whereKind: "shell" });
    expect(decidersOf(r).kind).toBe("role");
    expect(decidable(r)).toBe(false);
  });

  // A command's lines join with the mark the server's shell summary writes,
  // U+21B5 with a space on each side, so a second line shows on the row.
  // Any other hook call keeps the first line, what it acts on.
  it.each<[string, string, string | undefined, string]>([
    ["a command of one line", "shell.exec", "printf x", "shell.exec: printf x"],
    ["a command of three lines", "shell.exec", "echo cleanup:\nrm -rf ~/src\necho done", "shell.exec: echo cleanup: ↵ rm -rf ~/src ↵ echo done"],
    ["a command with empty lines, which read one mark", "shell.exec", "cd /w\n\n\nmake", "shell.exec: cd /w ↵ make"],
    ["a command with white space around its line breaks", "shell.exec", "  terraform apply  \n\t--auto-approve\n", "shell.exec: terraform apply ↵ --auto-approve"],
    ["a command cut in the middle", "shell.exec", "echo start\n...[3000 bytes elided]...\necho end", "shell.exec: echo start ↵ ...[3000 bytes elided]... ↵ echo end"],
    ["a command of empty lines only", "shell.exec", "\n \n", "shell.exec"],
    ["a command with no preview", "shell.exec", undefined, "shell.exec"],
    ["a file write, by its path alone", "file.write", "/w/b.txt\n\n{\n  \"content\": \"x\"\n}", "file.write: /w/b.txt"],
    ["a fetch, by its address alone", "net.fetch", "https://example.com/a\n\n{\n  \"url\": \"https://example.com/a\"\n}", "net.fetch: https://example.com/a"],
  ])("reads %s on the row", (_what, tool, preview, summary) => {
    expect(toSelfRow({ ...base, summary: { tool }, args_preview: preview }).summary).toBe(summary);
  });

  it("reads a command of three lines as one command on the row", () => {
    const r = toSelfRow({ ...base, summary: { tool: "shell.exec" }, args_preview: "echo cleanup:\nrm -rf ~/src\necho done" });
    expect(callOf(r.summary)).toEqual({ where: "shell", call: "echo cleanup: ↵ rm -rf ~/src ↵ echo done", whereKind: "shell" });
  });

  it.each([
    ["the server's hook lane on an MCP call", { lane: "hook" }, "hook"],
    ["the server's gateway lane on a command an approval_request raised", { lane: "gateway", summary: { tool: "shell.exec" } }, "gateway"],
    ["an MCP call from an older server, read as the gateway's", {}, "gateway"],
    ["a command from an older server, read as the hook's", { summary: { tool: "shell.exec" } }, "hook"],
  ])("reads the lane from %s", (_what, patch, lane) => {
    expect(toSelfRow({ ...base, ...patch } as ApproverRow).lane).toBe(lane);
  });

  it("maps a decided row with its decider, channel, device and reason", () => {
    const r = toSelfRow({ ...base, challenge: undefined, state: "denied", decided_by: "alice", decided_at: "2026-09-13T14:02:00Z", decided_via: { surface: "browser", device_id: "apd_7f3c" }, decided_reason: "walk cleanup", class: "ticket", grant_expires_at: null });
    expect(r.state).toBe("denied");
    expect(r.decidedByName).toBe("alice");
    expect(r.channel).toBe("browser");
    expect(r.decidedDeviceId).toBe("apd_7f3c");
    expect(r.decidedReason).toBe("walk cleanup");
    expect(kindOf(r)).toBe("ticket");
    expect(phaseOf(r)).toBe("denied");
    expect(decidable(r)).toBe(false);
  });
});
