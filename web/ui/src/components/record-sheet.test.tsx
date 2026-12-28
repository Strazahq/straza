import type * as React from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { RecordSheet } from "./record-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import { COPIED, SENTINEL, type Row, ceRow, joinCallEnds } from "@/lib/audit-words";
import { take } from "@/lib/handoff";
import { WRITE_RULE_FOR_CALL } from "@/lib/harness-words";
import { notify } from "@/lib/notify";
import { ENGINE_FIELDS } from "@/lib/policy-words";
import { navigate } from "@/lib/router";
import { mayWrite } from "@/lib/session";

vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
// The session answers no grant unless a suite names one, so the sheet
// offers no rule to write.
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), mayWrite: vi.fn() }));
// The Test a call sheet is its own suite; here only the call it is handed
// matters, so the seam stands in for it.
vi.mock("@/components/policy-test", () => ({
  PolicyTest: ({ open, prefill }: { open: boolean; prefill?: unknown }) => (open ? <div data-policy-test>{JSON.stringify(prefill)}</div> : null),
}));

const SESSION = "0199cf12-4b1e-7a3c-9d21-0b6e4f2a8c10";
const USER_ID = "0198b2c1-77aa-7f00-8e12-3c4d5e6f7a80";
const HASH = "c41b9e2f0a7d3b8e51c6d4f2a9e0b7c3d5f1a8e6b2c4d0f9a7e3b1c5d8f2a6e0";

// row reads one wire record the way the screen does, so the sheet is
// tested on the same reading the table renders.
const row = (data: Record<string, unknown>, type = "straza.audit.tool", username = "joe-java-developer-agent", about?: string): Row =>
  ceRow({ seq: 4210, ce: JSON.stringify({ specversion: "1.0", type, source: "straza", time: "2026-09-12T10:45:01Z", data }), hash: HASH, prevHash: "ab12", username, about });

const DENY = { session: SESSION, user: USER_ID, tool: "shell.exec", command: "rm -rf ./build", effect: "deny", ruleId: "no-destructive-delete", setName: "dev-guardrails", reason: "Straza: destructive delete is refused for role dev", snapshot: "sha256:4b1e" };
const MCP = { session: SESSION, user: USER_ID, app: "midpoint", toolName: "assign_role", effect: "approve", ruleId: "iga-writes", setName: "iga" };
const SENTINEL_ROW = row({ session: SESSION, detector: "burst-deny", severity: "critical", evidence: [1, 2, 3], reason: "9 refusals in 60 s in one session" }, "straza.audit.sentinel", "");

// blocks names the sheet's blocks in the order they are rendered.
const blocks = () => [...document.querySelectorAll("[data-record-sheet] [data-why], [data-record-sheet] [data-sentinel-strip], [data-record-sheet] [data-record-card], [data-record-sheet] [data-section]")]
  .map((e) => e.getAttribute("data-section") || (e.hasAttribute("data-why") ? "why" : e.hasAttribute("data-record-card") ? "record" : "sentinel"));

const show = (r: Row, props: Partial<React.ComponentProps<typeof RecordSheet>> = {}) =>
  render(<TooltipProvider><RecordSheet row={r} open={true} onOpenChange={() => {}} revoked={false} verified={true} {...props} /></TooltipProvider>);

describe("the record sheet", () => {
  beforeEach(() => {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: vi.fn(() => Promise.resolve()) } });
  });

  it("names the record, its subject and its session, then leads with the why box", async () => {
    show(row(DENY));
    expect(screen.getByRole("heading", { name: "Record 4210 tool call" })).toBeTruthy();
    expect(screen.getByText("joe-java-developer-agent, 2026-09-12 10:45:01 UTC, session", { exact: false }).textContent)
      .toBe("joe-java-developer-agent, 2026-09-12 10:45:01 UTC, session 0199cf12-4b1e…");
    expect(blocks()).toEqual(["why", "What ran", "Chain", "The record as stored"]);
    const why = document.querySelector("[data-why]") as HTMLElement;
    expect(why.textContent).toContain("Denied");
    expect(why.textContent).toContain("Decided by policy rule no-destructive-delete in policy dev-guardrails: Straza: destructive delete is refused for role dev");
    expect(why.textContent).not.toContain("effect=deny");
    await userEvent.click(screen.getByRole("button", { name: ENGINE_FIELDS }));
    expect(why.textContent).toContain("effect=deny · ruleId=no-destructive-delete · setName=dev-guardrails · snapshot=sha256:4b1e");
  });

  it.each([
    { name: "a refusal", data: DENY, type: "straza.audit.tool", tone: "danger", word: "Denied", meta: "shell.exec", held: false },
    { name: "a held call", data: MCP, type: "straza.audit.mcp", tone: "warn", word: "Needs approval", meta: "midpoint.assign_role", held: true },
    { name: "an allowance", data: { ...DENY, effect: "allow" }, type: "straza.audit.tool", tone: "ok", word: "Allowed", meta: "shell.exec", held: false },
  ])("sets the verdict of $name on a neutral card, its word and dot in its tone, and the call under What ran", ({ data, type, tone, word, meta, held }) => {
    show(row(data, type));
    const why = document.querySelector("[data-why]") as HTMLElement;
    expect(why.className).toContain("bg-card");
    expect(why.className).not.toContain("-bg");
    expect(why.getAttribute("data-tone")).toBe(tone);
    const verdict = why.querySelector("[data-outcome]") as HTMLElement;
    expect(verdict.textContent).toBe(word);
    expect(verdict.className).toContain("text-" + tone);
    // Only a call the gateway held says that a person answers after the record.
    expect(why.textContent?.includes("The gateway records the policy's outcome before a person answers.")).toBe(held);
    expect(document.querySelector("[data-call]")).toBeNull();
    const ran = document.querySelector("[data-section=\"What ran\"]") as HTMLElement;
    expect((ran.querySelector("[data-what-ran-meta]") as HTMLElement).textContent).toBe(meta);
  });

  it("lays the command out as its steps under What ran", () => {
    show(row(DENY));
    const ran = document.querySelector("[data-section=\"What ran\"]") as HTMLElement;
    expect([...ran.querySelectorAll("[data-step-line]")].map((e) => e.textContent)).toEqual(["rm -rf ./build"]);
  });

  it("leaves What ran out when the record names no call", () => {
    show(row({ session: SESSION, user: USER_ID, effect: "allow", ruleId: "dev-reads", setName: "dev-guardrails" }));
    expect((document.querySelector("[data-why]") as HTMLElement).textContent).toContain("Allowed");
    expect(document.querySelector("[data-section=\"What ran\"]")).toBeNull();
  });

  it.each([
    ["a record that carries no rule", { ...DENY, ruleId: "", setName: "", reason: "no rule matched this call" }, "no rule matched this call"],
    ["a request refused for a revocation", { session: SESSION, user: USER_ID, event: "request", tool: "", app: "", toolName: "", effect: "deny", ruleId: "revoked", setName: "", reason: "Straza: this session is revoked." }, "Straza: this session is revoked."],
    ["a record with neither a rule nor a reason", { session: SESSION, user: USER_ID, tool: "shell.exec", command: "ls", effect: "deny" }, "No policy rule was recorded for this call."],
  ])("says the basis of %s as the record has it", (_, data, basis) => {
    show(row(data, "straza.audit.mcp"));
    const why = document.querySelector("[data-why]") as HTMLElement;
    expect((why.querySelector("p") as HTMLElement).textContent).toBe(basis);
    expect(why.textContent).not.toContain(" in policy :");
  });

  it("says the policy name was not recorded on a record written before the field existed", () => {
    const { setName, ...old } = DENY;
    expect(setName).toBe("dev-guardrails");
    show(row(old));
    expect((document.querySelector("[data-why]") as HTMLElement).textContent)
      .toContain("Decided by policy rule no-destructive-delete. The policy's name was not recorded on this record.");
  });

  it("folds the record as it is stored, and shows it indented once opened", async () => {
    show(row(DENY));
    expect(document.querySelector("[data-section=\"The record as stored\"] pre")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "The record as stored" }));
    const stored = document.querySelector("[data-section=\"The record as stored\"] pre") as HTMLElement;
    expect(stored.textContent).toContain("\n  \"type\": \"straza.audit.tool\",");
    expect(stored.textContent).toContain("\n    \"effect\": \"deny\",");
  });

  it("names the hash it is signed by on one line, and copies it whole", async () => {
    show(row(DENY));
    const hash = document.querySelector("[data-hash]") as HTMLElement;
    expect(hash.textContent).toBe(HASH.slice(0, 16) + "…");
    expect(hash.getAttribute("title")).toBe(HASH);
    await userEvent.click(screen.getByRole("button", { name: "Copy hash" }));
    expect(navigator.clipboard.writeText).toHaveBeenCalledWith(HASH);
  });

  it("tells a verified chain check by its mark and its words, with no fill", () => {
    show(row(DENY));
    const chain = document.querySelector("[data-section=\"Chain\"]") as HTMLElement;
    expect(chain.className).not.toContain("-bg");
    const check = chain.querySelector("[data-chain-check]") as HTMLElement;
    expect(check.getAttribute("data-chain-check")).toBe("ok");
    expect(check.textContent).toBe("Hash matches the loaded chain.");
    expect(check.querySelector("svg")?.getAttribute("class")).toContain("text-ok");
  });

  it("says a search result was not re-hashed, and never in the verified tone", () => {
    show(row(DENY), { verified: false });
    expect(screen.getByText("Not verified in this browser.")).toBeTruthy();
    expect(screen.queryByText("Hash matches the loaded chain.")).toBeNull();
    const chain = document.querySelector("[data-section=\"Chain\"]") as HTMLElement;
    expect(chain.querySelector("[data-chain-check]")?.getAttribute("data-chain-check")).toBe("unknown");
    expect(chain.outerHTML).not.toContain("-ok");
    expect(chain.querySelector("svg")).toBeNull();
  });

  it("leads a sentinel verdict with its strip, then its card, and hands the revoke back to the screen", async () => {
    const onRevoke = vi.fn();
    show(SENTINEL_ROW, { onRevoke });
    expect(blocks()).toEqual(["sentinel", "record", "Chain", "The record as stored"]);
    const strip = document.querySelector("[data-sentinel-strip]") as HTMLElement;
    expect(strip.textContent).toBe("criticalburst-deny0199cf12-4b1e…" + SENTINEL + "Revoke session");
    expect(document.querySelector("[data-why]")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Revoke session" }));
    expect(onRevoke).toHaveBeenCalledWith(SENTINEL_ROW);
  });

  it.each([
    ["a windowed verdict", { session: SESSION, detector: "denyBurst", severity: "warn", evidence: ["e1", "e2", "e3"], window: "60s", reason: "9 refusals in 60 s in one session" }, [["Window", ["60s"]], ["Evidence", ["3"]]]],
    ["a verdict with no window", { session: SESSION, detector: "credentialEcho", severity: "critical", evidence: ["e1"], reason: "The MCP server ticketdesk answered with the credential Straza injects." }, [["Evidence", ["1"]]]],
  ])("sets the reason of %s on its card, with its window and its evidence", (_, data, want) => {
    show(row(data, "straza.audit.sentinel", ""));
    const card = document.querySelector("[data-record-card]") as HTMLElement;
    expect(card.querySelector("[data-record-label]")).toBeNull();
    expect((card.querySelector("[data-record-reason]") as HTMLElement).textContent).toBe(data.reason);
    expect([...card.querySelectorAll("[data-facts] dt")].map((dt) => [dt.textContent, [...(dt.nextElementSibling?.querySelectorAll("[data-fact-value]") || [])].map((p) => p.textContent)])).toEqual(want);
  });

  it("replaces the revoke with the badge once the session is revoked", () => {
    show(SENTINEL_ROW, { onRevoke: vi.fn(), revoked: true });
    expect(screen.queryByRole("button", { name: "Revoke session" })).toBeNull();
    expect(screen.getByText("session revoked")).toBeTruthy();
  });

  it("copies the record as JSON and says it was copied", async () => {
    const r = row(DENY);
    show(r);
    await userEvent.click(screen.getByRole("button", { name: "Copy as JSON" }));
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith(COPIED));
    expect(navigator.clipboard.writeText).toHaveBeenCalledWith(r.raw);
  });

  it("opens Test a call with the call the record decided", async () => {
    show(row(DENY));
    const foot = document.querySelector("[data-slot=\"sheet-footer\"]") as HTMLElement;
    expect(within(foot).getAllByRole("button").map((b) => b.textContent)).toEqual(["Test this call", "Copy as JSON", "Close"]);
    await userEvent.click(within(foot).getByRole("button", { name: "Test this call" }));
    expect(JSON.parse((document.querySelector("[data-policy-test]") as HTMLElement).textContent || "{}"))
      .toEqual({ user: "joe-java-developer-agent", lane: "shell", app: "", tool: "", command: "rm -rf ./build", path: "" });
  });

  it("opens a gateway record on the MCP lane, with its server and tool", async () => {
    show(row(MCP, "straza.audit.mcp"));
    await userEvent.click(screen.getByRole("button", { name: "Test this call" }));
    expect(JSON.parse((document.querySelector("[data-policy-test]") as HTMLElement).textContent || "{}"))
      .toEqual({ user: "joe-java-developer-agent", lane: "mcp", app: "midpoint", tool: "assign_role", command: "", path: "" });
  });

  it.each([
    ["the repo it named", { type: "repo", reach: "argument", value: "Strazahq/pay-api", id: "9012332" }, { value: "Strazahq/pay-api", id: "9012332" }],
    ["no repo when the record cut the value", { type: "repo", reach: "argument", value: "x".repeat(512), valueTruncated: true, valueSha256: "0f1e" }, undefined],
  ])("opens Test a call with %s", async (_, object, want) => {
    show(row({ ...MCP, app: "ghapp", toolName: "pr_create", object }, "straza.audit.mcp"));
    await userEvent.click(screen.getByRole("button", { name: "Test this call" }));
    const prefill = JSON.parse((document.querySelector("[data-policy-test]") as HTMLElement).textContent || "{}");
    expect(prefill.object).toEqual(want);
    expect(prefill.tool).toBe("pr_create");
  });

  it("offers no test on a record that decided no call", () => {
    show(SENTINEL_ROW);
    expect(screen.queryByRole("button", { name: "Test this call" })).toBeNull();
    expect(document.querySelector("[data-policy-test]")).toBeNull();
  });

  it.each([
    ["a served tool list", { ...MCP, event: "tools.list", tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", reason: "catalog served", count: 5 }],
    ["a served view list", { ...MCP, event: "resources.list", tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", reason: "views served", count: 1 }],
    ["a view read", { ...MCP, event: "resources.read", tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", reason: "view served", uri: "ui://midpoint/board" }],
    ["a request refused for a revocation", { ...MCP, event: "request", tool: "", toolName: "", effect: "deny", ruleId: "revoked", setName: "", reason: "Straza: this session is revoked." }],
    ["a withheld reply of the old shape", { ...MCP, event: "tool.post", tool: "mcp.call", effect: "deny", reason: "Straza: the reply was withheld." }],
  ])("offers no test on %s, which is no decision of a call to a tool", (_, data) => {
    show(row(data, "straza.audit.mcp"));
    expect(document.querySelector("[data-why]")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Test this call" })).toBeNull();
  });

  it("offers the test on a call the rate limit refused, since the record marks it only in its reason", () => {
    show(row({ ...MCP, event: "tool.pre", tool: "mcp.call", effect: "deny", ruleId: "", setName: "", reason: "Straza: rate limit exceeded for the MCP server \"midpoint\" (5 rps). Wait a few seconds, then try the call once more. If it is denied again, tell the user." }, "straza.audit.mcp"));
    expect(screen.getByRole("button", { name: "Test this call" })).toBeTruthy();
  });

  it.each([
    { name: "a listed repo", object: { type: "repo", reach: "argument", value: "Strazahq/pay-api", id: "9012332" }, fact: "Strazahq/pay-api id 9012332" },
    { name: "a repo the list does not hold", object: { type: "repo", reach: "argument", value: "Strazahq/old" }, fact: "Strazahq/old not in the repo list" },
    { name: "a cut value", object: { type: "repo", reach: "argument", value: "x".repeat(512), valueTruncated: true, valueSha256: "0f1e2d3c4b5a69788796a5b4c3d2e1f0" }, fact: "x".repeat(512) + " not in the repo list, cut at 512 bytes, SHA-256 0f1e2d3c4b5a…" },
  ])("names $name on a fact row under the call, labelled by the server's type", ({ object, fact }) => {
    show(row({ ...MCP, app: "ghapp", toolName: "pr_create", effect: "allow", object }, "straza.audit.mcp"));
    const why = document.querySelector("[data-why]") as HTMLElement;
    const label = within(why).getByText("Repo");
    expect(label.tagName).toBe("DT");
    expect((label.nextElementSibling as HTMLElement).textContent).toBe(fact);
  });

  it("shows no fact row for a call that names no repo", () => {
    show(row({ ...MCP, object: { type: "repo", reach: "credential" } }, "straza.audit.mcp"));
    expect(document.querySelector("[data-why] [data-facts]")).toBeNull();
  });

  // whyFacts reads the verdict card's fact rows as each label with its
  // values, and how each value is drawn.
  const whyFacts = () => [...document.querySelectorAll("[data-why] [data-facts] dt")].map((dt) => [dt.textContent, [...(dt.nextElementSibling?.querySelectorAll("[data-fact-value]") || [])].map((p) => p.textContent + (p.className.includes("rounded-pill") ? "" : " [" + p.getAttribute("data-fact-value") + "]"))]);

  it.each([
    ["a call on a sponsor's row through a role", { ...MCP, effect: "allow", harness: "claude-code", bindingId: "b-1", role: "ticket-agents", credentialId: "c-1", credentialSource: "sponsor", credentialOwner: USER_ID }, [["Role", ["ticket-agents"]], ["Credential", ["sponsor", USER_ID]], ["Harness", ["claude-code"]]]],
    ["an issued git grant", { ...MCP, effect: "allow", event: "grant", grant: { jti: "j-1", op: "push", aud: "git", exp: "2026-09-12T10:50:01Z" } }, [["Grant", ["push [tag]"]], ["Expires", ["2026-09-12 10:50:01 UTC"]]]],
    ["a served tool list", { ...MCP, event: "tools.list", tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", reason: "catalog served", count: 5 }, [["Server", ["midpoint"]], ["Tools", ["5"]]]],
  ])("lists the facts of %s on the verdict card", (_, data, want) => {
    show(row(data, "straza.audit.mcp"));
    expect(whyFacts()).toEqual(want);
  });

  it("sets the object row first, then the call's facts", () => {
    show(row({ ...MCP, effect: "allow", harness: "claude-code", object: { type: "ticket", reach: "argument", value: "TCK-7", id: "7" } }, "straza.audit.mcp"));
    expect([...document.querySelectorAll("[data-why] [data-facts] dt")].map((dt) => dt.textContent)).toEqual(["Ticket", "Harness"]);
  });

  it("gives a draft submit the size of its arguments in place of saying it holds none", () => {
    show(row({ ...MCP, app: "straza", toolName: "draft_submit", effect: "deny", ruleId: "", setName: "", reason: "Straza: the draft holds a secret.", argumentsDigest: "9f2c", argumentsSize: 412 }, "straza.audit.mcp"));
    expect(whyFacts()).toEqual([["Arguments", ["412 bytes"]]]);
    expect(screen.queryByText("The record holds no arguments for this call.")).toBeNull();
  });

  it("closes on the footer's Close", async () => {
    const onOpenChange = vi.fn();
    show(row(DENY), { onOpenChange });
    const foot = document.querySelector("[data-slot=\"sheet-footer\"]") as HTMLElement;
    await userEvent.click(within(foot).getByRole("button", { name: "Close" }));
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });
});

describe("a record that decided no call", () => {
  // facts reads the card's fact rows as each label with its values, a value
  // drawn other than as a pill marked with how it is drawn.
  const facts = () => [...document.querySelectorAll("[data-record-card] [data-facts] dt")].map((dt) => [dt.textContent, [...(dt.nextElementSibling?.querySelectorAll("[data-fact-value]") || [])].map((p) => p.textContent + (p.className.includes("rounded-pill") ? "" : " [" + p.getAttribute("data-fact-value") + "]"))]);
  const card = () => document.querySelector("[data-record-card]") as HTMLElement;

  it.each([
    {
      name: "a user Entra changed", type: "straza.audit.admin",
      data: { action: "user.update", target: USER_ID, user: USER_ID, username: "dan@example.com", changed: ["origin", "entra_agent_id"], origin: "entra", reason: "Entra took over the account" },
      label: "Changed a user", facts: [["User", ["dan@example.com"]], ["Changed", ["origin", "entra agent id"]], ["Origin", ["Entra"]], ["Target", [USER_ID]]], reason: "Entra took over the account",
    },
    {
      name: "a role midpoint assigned to a user the server named", type: "straza.audit.admin", about: "alice",
      data: { action: "roles.assign", target: "as-7", user: USER_ID, role: "dev", roleId: "r-dev", origin: "scim", actor: "midpoint", actorId: "tok-1", actorVia: "api-token" },
      label: "Assigned a role", facts: [["User", ["alice"]], ["Role", ["dev"]], ["Origin", ["scim"]], ["Via", ["api-token [tag]"]], ["Target", ["as-7"]]], reason: null,
    },
    {
      name: "a role midpoint assigned to a user the server could not name", type: "straza.audit.admin",
      data: { action: "roles.assign", target: "as-7", user: USER_ID, role: "dev", roleId: "r-dev", origin: "scim", actor: "midpoint", actorId: "tok-1", actorVia: "api-token" },
      label: "Assigned a role", facts: [["User", [USER_ID]], ["Role", ["dev"]], ["Origin", ["scim"]], ["Via", ["api-token [tag]"]], ["Target", ["as-7"]]], reason: null,
    },
    {
      name: "a revocation", type: "straza.revocation.user",
      data: { user: USER_ID, reason: "deactivated via SCIM", origin: "scim" },
      label: "Revoked a user's access", facts: [["Origin", ["scim"]]], reason: "deactivated via SCIM",
    },
    {
      name: "a role's group in Entra", type: "straza.audit.admin",
      data: { action: "entra.group.create", role: "finance-readers", group: "5d2a7c1e-9b40-4f6e-8a11-3c0d5e7f9a21", name: "Straza: finance-readers", description: "Members of this group hold the Straza role finance-readers." },
      label: "Created a role's group in Entra", facts: [["Role", ["finance-readers"]], ["Group", ["5d2a7c1e-9b40-4f6e-8a11-3c0d5e7f9a21"]], ["Name", ["Straza: finance-readers"]], ["Description", ["Members of this group hold the Straza role finance-readers."]]], reason: null,
    },
    {
      name: "a refused admin change", type: "straza.audit.admin",
      data: { action: "admin.refused", route: "DELETE /v1/admin/users/{id}", httpStatus: 403, reason: "token lacks scope identity:write", target: USER_ID, actor: "iga-reader", actorVia: "api-token" },
      label: "Refused an admin change", facts: [["Route", ["DELETE /v1/admin/users/{id}"]], ["Via", ["api-token [tag]"]], ["HTTP status", ["403"]], ["Target", [USER_ID]]], reason: "token lacks scope identity:write",
    },
  ])("leads $name with what happened, its facts and its reason", ({ type, data, label, facts: want, reason, about }) => {
    show(row(data, type, "dan@example.com", about));
    expect(blocks()).toEqual(["record", "Chain", "The record as stored"]);
    expect((card().querySelector("[data-record-label]") as HTMLElement).textContent).toBe(label);
    expect(facts()).toEqual(want);
    expect(card().querySelector("[data-record-reason]")?.textContent ?? null).toBe(reason);
  });

  // The rows below assert no label line, which the table's words decide.
  it.each([
    {
      name: "a phone an admin enrolled for themselves, named by the Who", type: "straza.audit.admin",
      data: { action: "enroll-token.create", target: USER_ID, user: USER_ID, actor: "dan@example.com", actorId: USER_ID, actorVia: "session", channel: "mobile", self: true },
      facts: [["User", ["dan@example.com"]], ["Via", ["session [tag]"]], ["Channel", ["mobile [tag]"]], ["Target", [USER_ID]]], reason: null,
    },
    {
      name: "a policy turned on, named as the policy", type: "straza.audit.admin",
      data: { action: "policy.activate", actor: "alice", actorId: "u-1", actorVia: "session", draft: "210", id: "p-1", name: "ticket-guard", snapshot: "ff39e734" },
      facts: [["Policy", ["ticket-guard"]], ["Via", ["session [tag]"]], ["Version", ["ff39e734"]], ["Draft", ["210"]]], reason: null,
    },
    {
      name: "a draft with its items", type: "straza.audit.admin",
      data: { action: "draft.create", actor: "alice", actorId: "u-1", actorVia: "session", door: "console", draft: "94", items: [{ kind: "PolicySet", name: "ticket-guard", op: "put" }, { kind: "Role", name: "ticket-old", op: "remove" }], revision: 1 },
      facts: [["Via", ["session [tag]"]], ["Draft", ["94"]], ["Items", ["Policy ticket-guard put [lines]", "Role ticket-old removed [lines]"]]], reason: null,
    },
    {
      name: "a sign-in", type: "straza.audit.authn",
      data: { action: "login", outcome: "success", via: "id-token", user: "dan@example.com", session: SESSION, harness: "claude-code", sourceIp: "172.18.0.15", userAgent: "Go-http-client/1.1" },
      facts: [["Outcome", ["success [tag]"]], ["Sign-in", ["id-token [tag]"]], ["Address", ["172.18.0.15"]], ["Client", ["Go-http-client/1.1"]], ["Harness", ["claude-code"]]], reason: null,
    },
    {
      name: "an approval request with the agent's justification", type: "straza.audit.approval",
      data: { phase: "request", approvalId: "ap-1", session: SESSION, user: USER_ID, rule: "ticket-close-hold", set: "ticket-guard", lane: "gateway", summary: "mcp.call ticketdesk:close_ticket", state: "pending", justification: "the customer confirmed the fix" },
      facts: [["Justification", ["the customer confirmed the fix [words]"]], ["Policy", ["ticket-guard"]], ["Request", ["ap-1"]]], reason: null,
    },
    {
      name: "the loss record of a client", type: "straza.audit.tool",
      data: { session: SESSION, user: USER_ID, event: "audit.dropped", reason: "The Straza background service on this machine lost 2 audit records of this user.", droppedRecords: 2, oversizeRecords: 0, evictedFiles: 0, evictedRecords: 0, refusedCalls: 0, dropEvents: 2, unwrittenRecords: 2, firstDrop: "2026-11-26T21:16:50Z", lastDrop: "2026-11-26T21:18:05Z" },
      facts: [["Dropped", ["2"]], ["Oversize", ["0"]], ["Evicted", ["0"]], ["Refused calls", ["0"]], ["Unwritten", ["2"]], ["First", ["2026-11-26 21:16:50 UTC"]], ["Last", ["2026-11-26 21:18:05 UTC"]]], reason: "The Straza background service on this machine lost 2 audit records of this user.",
    },
    {
      name: "a request that a changed rule closed", type: "straza.audit.approval",
      data: { phase: "resolution", approvalId: "ap-2", session: SESSION, user: USER_ID, rule: "ticket-close-hold", set: "ticket-guard", lane: "gateway", summary: "mcp.call ticketdesk:close_ticket", state: "expired", reason: "the rule or its deciders changed" },
      facts: [["Policy", ["ticket-guard"]], ["Request", ["ap-2"]]], reason: "the rule or its deciders changed",
    },
    {
      name: "uploaded records that strazad refused", type: "straza.audit.tool",
      data: { session: SESSION, user: USER_ID, harness: "claude-code", event: "audit.refused", namedSession: "s-0", refusedRecords: 2, firstRecord: "rec-1", reason: "strazad refused these records because the session they name belongs to another user. The client has deleted them, so this record is their only trace." },
      facts: [["Refused", ["2"]], ["Named session", ["s-0"]], ["First record", ["rec-1"]]], reason: "strazad refused these records because the session they name belongs to another user. The client has deleted them, so this record is their only trace.",
    },
  ])("lists the facts of $name on its card, with its reason", ({ type, data, facts: want, reason }) => {
    show(row(data, type, "dan@example.com"));
    expect(blocks()).toEqual(["record", "Chain", "The record as stored"]);
    expect(facts()).toEqual(want);
    expect(card().querySelector("[data-record-reason]")?.textContent ?? null).toBe(reason);
  });

  it("sets a recheck's detail under its reason, as a paragraph", () => {
    show(row({ action: "apps.recheck", actor: "alice", actorId: "u-1", actorVia: "session", app: "ticketdesk", status: "degraded", detail: "calling \"tools/list\": failed to read body" }, "straza.audit.admin", "alice"));
    expect(facts()).toEqual([["Via", ["session [tag]"]], ["Server", ["ticketdesk"]], ["Status", ["degraded [tag]"]]]);
    expect((card().querySelector("[data-record-detail]") as HTMLElement).textContent).toBe("calling \"tools/list\": failed to read body");
  });

  it("leaves the card out where the verdict card or the sentinel strip says it", () => {
    show(row(DENY));
    expect(card()).toBeNull();
  });
});

describe("a gateway record of how a call ended", () => {
  const ALLOW_ID = "019a54d2-7e31-7c40-8d11-2a3b4c5d6f01";
  const ENDED = { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", event: "tool.post", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", ruleId: "allow-billing-reads", setName: "finance", snapshot: "sha256:44f0be1c", call: ALLOW_ID };
  const card = () => document.querySelector("[data-record-card]") as HTMLElement;
  // facts reads the card's fact rows as each label with its value's text.
  const facts = () => [...card().querySelectorAll("[data-facts] dt")].map((dt) => [dt.textContent, (dt.nextElementSibling as HTMLElement).textContent]);
  const foot = () => within(document.querySelector("[data-slot=\"sheet-footer\"]") as HTMLElement).getAllByRole("button").map((b) => b.textContent);

  it.each([
    { name: "an ok call", data: { ...ENDED, outcome: "ok", durationMs: 212 }, tone: "ok", facts: [["Outcome", "ok"], ["Duration", "212 ms"], ["Call", ALLOW_ID]] },
    { name: "a tool error", data: { ...ENDED, outcome: "tool_error", durationMs: 9999 }, tone: "warn", facts: [["Outcome", "tool error"], ["Duration", "9,999 ms"], ["Call", ALLOW_ID]] },
    { name: "a call that timed out", data: { ...ENDED, outcome: "timeout", durationMs: 30000 }, tone: "warn", facts: [["Outcome", "timeout"], ["Duration", "30.0 s"], ["Call", ALLOW_ID]] },
    { name: "a failed call with its error class", data: { ...ENDED, outcome: "error", durationMs: 48, errorClass: "credential_rejected" }, tone: "danger", facts: [["Outcome", "error"], ["Duration", "48 ms"], ["Error", "credential rejected"], ["Call", ALLOW_ID]] },
    { name: "an unknown end with its error class", data: { ...ENDED, outcome: "unknown", durationMs: 0, errorClass: "upstream_failed" }, tone: "warn", facts: [["Outcome", "unknown"], ["Duration", "0 ms"], ["Error", "upstream failed"], ["Call", ALLOW_ID]] },
    { name: "an ok call through a role", data: { ...ENDED, bindingId: "0197fa3d-6666-7abc-9def-000000000006", role: "finance-analyst", outcome: "ok", durationMs: 212 }, tone: "ok", facts: [["Outcome", "ok"], ["Duration", "212 ms"], ["Call", ALLOW_ID], ["Role", "finance-analyst"]] },
    // A REST API server's call that got an answer names the API's status.
    { name: "an ok call of a REST API", data: { ...ENDED, outcome: "ok", durationMs: 96, httpStatus: 200 }, tone: "ok", facts: [["Outcome", "ok"], ["HTTP status", "200"], ["Duration", "96 ms"], ["Call", ALLOW_ID]] },
    { name: "a REST API call the API answered 404", data: { ...ENDED, outcome: "tool_error", durationMs: 51, httpStatus: 404 }, tone: "warn", facts: [["Outcome", "tool error"], ["HTTP status", "404"], ["Duration", "51 ms"], ["Call", ALLOW_ID]] },
    { name: "a REST API call the API rate limited", data: { ...ENDED, outcome: "error", durationMs: 184, errorClass: "rate_limited", httpStatus: 429 }, tone: "danger", facts: [["Outcome", "error"], ["HTTP status", "429"], ["Duration", "184 ms"], ["Error", "rate limited"], ["Call", ALLOW_ID]] },
    { name: "a status that is not a number", data: { ...ENDED, outcome: "ok", durationMs: 96, httpStatus: "200" }, tone: "ok", facts: [["Outcome", "ok"], ["Duration", "96 ms"], ["Call", ALLOW_ID]] },
  ])("leads $name with the call, its outcome, duration, error class and the call it follows", ({ data, tone, facts: want }) => {
    show(row(data, "straza.audit.mcp"));
    expect(blocks()).toEqual(["record", "Chain", "The record as stored"]);
    expect((card().querySelector("[data-record-label]") as HTMLElement).textContent).toBe("billing-api.get_invoice");
    expect(facts()).toEqual(want);
    const chip = card().querySelector("[data-call-outcome]") as HTMLElement;
    expect(chip.getAttribute("data-tone")).toBe(tone);
    expect((card().querySelector("[data-duration]") as HTMLElement).className).toContain("rounded-pill");
    // The error class is a name, so it is a bordered tag.
    const cls = card().querySelector("[data-error-class]") as HTMLElement | null;
    expect(cls === null).toBe(!("errorClass" in data));
    if (cls) expect(cls.className).toContain("border-border");
    // The HTTP status is a fact, so it is a round pill.
    const http = card().querySelector("[data-http-status]") as HTMLElement | null;
    expect(http === null).toBe(!want.some(([label]) => label === "HTTP status"));
    if (http) expect(http.className).toContain("rounded-pill");
    expect(card().querySelector("[data-record-reason]")).toBeNull();
  });

  it("shows nothing of a decision: no verdict, no why, no call to test and no rule to write", () => {
    vi.mocked(mayWrite).mockImplementation((area) => area === "policy");
    try {
      show(row({ ...ENDED, outcome: "error", durationMs: 48, errorClass: "refused" }, "straza.audit.mcp"));
      expect(document.querySelector("[data-why]")).toBeNull();
      expect(document.querySelector("[data-outcome]")).toBeNull();
      expect(screen.queryByRole("button", { name: ENGINE_FIELDS })).toBeNull();
      expect(document.querySelector("[data-section=\"What ran\"]")).toBeNull();
      expect(foot()).toEqual(["Copy as JSON", "Close"]);
    } finally {
      vi.mocked(mayWrite).mockReset();
    }
  });

  it("keeps a withheld reply of the old shape a refusal with its why, and no outcome rows", () => {
    show(row({ ...ENDED, arguments: "{\"invoice\":\"INV-20431\"}", effect: "deny", reason: "Straza: the reply of the tool get_invoice on the MCP server billing-api was withheld." }, "straza.audit.mcp"));
    expect(blocks()).toEqual(["why", "What ran", "Chain", "The record as stored"]);
    expect((document.querySelector("[data-why] [data-outcome]") as HTMLElement).textContent).toBe("Denied");
    expect(document.querySelector("[data-call-outcome]")).toBeNull();
    expect(screen.queryByText("Duration")).toBeNull();
    expect(screen.queryByText("Call")).toBeNull();
  });

  // The call's allow record under ALLOW_ID and its end that went ok, read
  // the way the screen reads them, and the allow row once it took over that
  // end.
  const record = (seq: number, data: Record<string, unknown>, id = "") =>
    ceRow({ seq, ce: JSON.stringify({ specversion: "1.0", id, type: "straza.audit.mcp", source: "straza", time: "2026-11-29T10:00:00Z", data }), hash: HASH, prevHash: "ab12", username: "joe-java-developer-agent" });
  const ALLOW = { ...ENDED, event: "tool.pre", call: undefined, effect: "allow", arguments: "{\"invoice\":\"INV-1\"}" };
  const allowRow = (extra: Record<string, unknown> = {}) => record(5001, { ...ALLOW, ...extra }, ALLOW_ID);
  const endRow = record(5002, { ...ENDED, outcome: "ok", durationMs: 212 }, "019a54d2-7e31-7e00-8d11-2a3b4c5d6f02");
  const tookOver = (allow: Row) => joinCallEnds([endRow, allow])[0];
  // whyFacts reads the verdict card's fact rows as each label with its value's text.
  const whyFacts = () => [...document.querySelectorAll("[data-why] [data-facts] dt")].map((dt) => [dt.textContent, (dt.nextElementSibling as HTMLElement).textContent]);

  it.each([
    { name: "a call that named no object", extra: {}, want: [["Harness", "claude-code/2.1.0"], ["Outcome", "ok"], ["Duration", "212 ms"], ["Call end", "5002"]] },
    {
      name: "a call on a listed repo", extra: { object: { type: "repo", reach: "argument", value: "Strazahq/pay-api", id: "9012332" } },
      want: [["Repo", "Strazahq/pay-api id 9012332"], ["Harness", "claude-code/2.1.0"], ["Outcome", "ok"], ["Duration", "212 ms"], ["Call end", "5002"]],
    },
  ])("shows the end of $name under the allow record's facts, and opens it", async ({ extra, want }) => {
    const onOpen = vi.fn();
    show(tookOver(allowRow(extra)), { onOpen });
    expect(blocks()).toEqual(["why", "What ran", "Chain", "The record as stored"]);
    expect((document.querySelector("[data-why] [data-outcome]") as HTMLElement).textContent).toBe("Allowed");
    expect(whyFacts()).toEqual(want);
    expect((document.querySelector("[data-why] [data-call-outcome]") as HTMLElement).getAttribute("data-tone")).toBe("ok");
    expect((document.querySelector("[data-why] [data-duration]") as HTMLElement).className).toContain("rounded-pill");
    await userEvent.click(screen.getByRole("button", { name: "5002" }));
    expect(onOpen).toHaveBeenCalledWith(endRow);
  });

  it("shows the HTTP status of the end an allow row took over", () => {
    const end = record(5002, { ...ENDED, outcome: "ok", durationMs: 96, httpStatus: 201 }, "019a54d2-7e31-7e00-8d11-2a3b4c5d6f02");
    show(joinCallEnds([end, allowRow()])[0], { onOpen: vi.fn() });
    expect(whyFacts()).toEqual([["Harness", "claude-code/2.1.0"], ["Outcome", "ok"], ["HTTP status", "201"], ["Duration", "96 ms"], ["Call end", "5002"]]);
  });

  it("shows no end on an allow record that took over none", () => {
    show(allowRow(), { onOpen: vi.fn() });
    expect(whyFacts()).toEqual([["Harness", "claude-code/2.1.0"]]);
    expect(screen.queryByText("Call end")).toBeNull();
  });

  it("opens the allow record from the Call row when it is loaded, by its seq with its id as the title", async () => {
    const onOpen = vi.fn();
    const allow = allowRow();
    show(endRow, { callRecord: allow, onOpen });
    expect(facts()).toEqual([["Outcome", "ok"], ["Duration", "212 ms"], ["Call", "5001"]]);
    const link = screen.getByRole("button", { name: "5001" });
    expect(link.getAttribute("title")).toBe(ALLOW_ID);
    await userEvent.click(link);
    expect(onOpen).toHaveBeenCalledWith(allow);
  });

  it("keeps the Call row the allow record's id when that record is not loaded", () => {
    show(endRow, { onOpen: vi.fn() });
    expect(facts()).toEqual([["Outcome", "ok"], ["Duration", "212 ms"], ["Call", ALLOW_ID]]);
    expect(screen.queryByRole("button", { name: ALLOW_ID })).toBeNull();
  });
});

describe("a call no rule decided", () => {
  // The hook's records of a call only a rule can let run: a tool of an MCP
  // server the harness runs itself, and a harness tool Straza does not
  // classify. Neither names a rule.
  const MACHINE = { session: SESSION, user: USER_ID, tool: "mcp.call", app: "claude-in-chrome", toolName: "navigate", effect: "deny", ruleId: "", reason: "no rule matched this call" };
  const HARNESS = { session: SESSION, user: USER_ID, tool: "other", toolName: "LSP", effect: "deny", ruleId: "", reason: "no rule matched this call" };
  const writeRule = () => document.querySelector("[data-write-rule]") as HTMLElement | null;

  beforeEach(() => {
    vi.mocked(mayWrite).mockImplementation((area) => area === "policy");
    vi.mocked(navigate).mockClear();
    take("policies-new");
  });

  it.each([
    ["a tool of a server on the person's machine", MACHINE, { lane: "mcp", app: "claude-in-chrome", tools: ["navigate"] }],
    ["a harness tool", HARNESS, { lane: "harness", tools: ["LSP"] }],
  ])("opens the New policy wizard on %s", async (_, data, door) => {
    show(row(data));
    expect(writeRule()?.textContent).toBe(WRITE_RULE_FOR_CALL);
    await userEvent.click(screen.getByRole("button", { name: WRITE_RULE_FOR_CALL }));
    expect(take("policies-new")).toEqual(door);
    expect(navigate).toHaveBeenCalledWith("policies", ["new"]);
  });

  it.each([
    ["a denial a rule decided", { ...MACHINE, ruleId: "deny-chrome", setName: "browser-guard" }, "straza.audit.tool"],
    ["a gateway record", MACHINE, "straza.audit.mcp"],
    ["a harness tool with no name", { ...HARNESS, toolName: "" }, "straza.audit.tool"],
    ["an allowance", { ...HARNESS, effect: "allow" }, "straza.audit.tool"],
  ])("offers no rule on %s", (_, data, type) => {
    show(row(data, type));
    expect(writeRule()).toBeNull();
  });

  it("offers no rule to a session that may not write policy", () => {
    vi.mocked(mayWrite).mockReturnValue(false);
    show(row(MACHINE));
    expect(writeRule()).toBeNull();
  });
});
