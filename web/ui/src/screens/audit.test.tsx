import { createHash } from "node:crypto";
import * as React from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Audit } from "./audit";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type AuditRow, listAudit, listAuditPage, listUsers, overview, revokeSession } from "@/lib/api";
import { chainBroken, chainVerified, loadedWords, policyQuery, recordMissing, revokeBody, searchLine } from "@/lib/audit-words";
import { notify } from "@/lib/notify";
import { absTime } from "@/lib/words";

// The Audit screen over a chain whose hashes really verify: every fixture
// is linked the way internal/audit.Link writes it, hash = sha256(prevHash
// + "\n" + ce), so the browser's re-hashing here is the check it runs
// against strazad.

const SESSION = "0199cf12-4b1e-7a3c-9d21-0b6e4f2a8c10";
const USER_ID = "0198b2c1-77aa-7f00-8e12-3c4d5e6f7a80";
const JOE = "joe-java-developer-agent";
const SECRET = "the registry key is AKIAIOSFODNN7EXAMPLE";

type Seed = { ce: unknown; username?: string; decidedByUsername?: string };

// chain links seeds into contiguous records from startSeq, each one
// hashing the record before it.
function chain(startSeq: number, seeds: Seed[], startPrev = ""): AuditRow[] {
  let prev = startPrev;
  return seeds.map((s, i) => {
    const ce = JSON.stringify(s.ce);
    const hash = createHash("sha256").update(prev + "\n" + ce).digest("hex");
    const row: AuditRow = { seq: startSeq + i, ce, hash, prevHash: prev, username: s.username, decidedByUsername: s.decidedByUsername };
    prev = hash;
    return row;
  });
}

const read = (time: string): Seed => ({ ce: { type: "straza.audit.tool", time, data: { session: SESSION, user: USER_ID, tool: "read", paths: ["src/main/java/Billing.java"], effect: "allow", ruleId: "dev-reads" } }, username: JOE });

// The window the tail bootstraps on: an approval, a capture record that
// still carries its text, a held MCP call with no reason of its own, a
// refusal, a critical sentinel verdict, three identical reads and an
// admin action, in the order the chain wrote them.
const SEEDS: Seed[] = [
  { ce: { type: "straza.audit.approval", time: "2026-09-12T10:31:45Z", data: { summary: "mcp.call midpoint:assign_role", state: "approved", decidedBy: "0198b2c1-9999-7f00-8e12-3c4d5e6f7a80", decidedReason: "reviewed the target, fine", rule: "iga-writes", user: USER_ID } }, username: JOE, decidedByUsername: "judy" },
  { ce: { type: "straza.audit.prompt", time: "2026-09-12T10:44:20Z", data: { session: SESSION, user: USER_ID, contentBytes: 412, mode: "redact", contentHash: "sha256:8f43c1a09b2e7d5f4411", content: SECRET } }, username: JOE },
  { ce: { type: "straza.audit.mcp", time: "2026-09-12T10:44:58Z", data: { session: SESSION, user: USER_ID, app: "midpoint", toolName: "assign_role", effect: "approve", ruleId: "iga-writes", setName: "iga" } }, username: JOE },
  { ce: { type: "straza.audit.tool", time: "2026-09-12T10:45:01Z", data: { session: SESSION, user: USER_ID, tool: "shell.exec", command: "rm -rf ./build", effect: "deny", ruleId: "no-destructive-delete", setName: "dev-guardrails", reason: "Straza: destructive delete is refused for role dev" } }, username: JOE },
  { ce: { type: "straza.audit.sentinel", time: "2026-09-12T10:45:30Z", data: { session: SESSION, detector: "burst-deny", severity: "critical", evidence: [1, 2, 3, 4, 5, 6, 7, 8, 9], reason: "9 refusals in 60 s in one session" } } },
  read("2026-09-12T10:49:50Z"),
  read("2026-09-12T10:49:51Z"),
  read("2026-09-12T10:49:52Z"),
  { ce: { type: "straza.audit.admin", time: "2026-09-12T10:51:07Z", data: { action: "user.unlock carol", user: "0198b2c1-0000-7f00-8e12-3c4d5e6f7a80" } }, username: "alice" },
];

// The three records before the window, so Load older has a batch that
// links into the oldest record already held.
const OLDER_SEEDS: Seed[] = [
  { ce: { type: "straza.audit.tool", time: "2026-09-12T10:38:00Z", data: { session: SESSION, user: USER_ID, tool: "read", paths: ["deploy/helm/values.yaml"], effect: "allow", ruleId: "sre-reads" } }, username: "sam-sre-agent" },
  { ce: { type: "straza.audit.tool", time: "2026-09-12T10:38:02Z", data: { session: SESSION, user: USER_ID, tool: "read", paths: ["deploy/helm/Chart.yaml"], effect: "allow", ruleId: "sre-reads" } }, username: "sam-sre-agent" },
  { ce: { type: "straza.audit.tool", time: "2026-09-12T10:38:04Z", data: { session: SESSION, user: USER_ID, tool: "read", paths: ["deploy/helm/templates/deployment.yaml"], effect: "allow", ruleId: "sre-reads" } }, username: "sam-sre-agent" },
];

const OLDER = chain(4208, OLDER_SEEDS);
const WINDOW = chain(4211, SEEDS, OLDER[OLDER.length - 1].hash);
const HEAD = 4219;

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listAudit: vi.fn(),
  listAuditPage: vi.fn(),
  listUsers: vi.fn(),
  overview: vi.fn(),
  revokeSession: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

// serve answers each query the screen builds: the newest window, a live
// tick with nothing new, the batch before the window, or the server
// search when a filter is set.
const serve = (q: string, hits: AuditRow[] = []) => {
  const p = new URLSearchParams(q);
  if (p.get("limit") === "1000") return [];
  if (p.get("order") !== "desc") return OLDER;
  if (p.get("q") || p.get("effect") || p.get("user") || p.get("type")) return hits;
  return WINDOW.slice().reverse();
};

// The search reads its page with listAuditPage, which answers here what
// the listAudit mock serves, uncut, so each test's serve applies to the
// search too. A test of a page the server cut sets its own.
const uncut = (q: string) => vi.mocked(listAudit)(q).then((rows) => ({ rows, cut: false }));

const failure = (message: string, status: number, unreachable = false) => Object.assign(new Error(message), { status, unreachable });

const mount = () => render(<TooltipProvider><Audit /></TooltipProvider>);

// rows returns the seq of every row on screen, in table order.
const rows = () => screen.queryAllByRole("button", { name: /^Open / }).filter((b) => b.hasAttribute("data-seq")).map((b) => b.getAttribute("data-seq"));

// cell reads one column of one row, by the seq the row carries.
const cell = (seq: number, index: number) => {
  const row = document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement;
  return (row.children[index] as HTMLElement).textContent || "";
};

const SEQ = 0, TIME = 1, WHO = 2, TYPE = 3, EFFECT = 4, WHAT = 5, REASON = 6;

describe("the Audit screen", () => {
  beforeEach(() => {
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q)));
    vi.mocked(listAuditPage).mockImplementation(uncut);
    vi.mocked(listUsers).mockResolvedValue({ items: [], next_cursor: "" });
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: HEAD } });
    vi.mocked(revokeSession).mockResolvedValue({ status: "revoked" });
  });

  it("does not report a verified or empty chain before the first read finishes", async () => {
    let finish!: (rows: AuditRow[]) => void;
    vi.mocked(listAudit).mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    mount();
    expect(screen.getByRole("status").textContent).toContain("Checking audit chain");
    expect(screen.queryByText("Chain verified")).toBeNull();
    expect(screen.queryByText(/Nothing has been decided/)).toBeNull();
    finish(WINDOW.slice().reverse());
    await screen.findByRole("button", { name: "Open 4219" });
    expect(screen.getByRole("status").textContent).toContain("Chain verified");
  });

  it("does not report verification when the initial audit read fails", async () => {
    vi.mocked(listAudit).mockRejectedValue(failure("unreachable", 0, true));
    mount();
    await screen.findByText("Audit unavailable");
    expect(screen.queryByText("Chain verified")).toBeNull();
    expect(screen.getByText("No audit records available.")).toBeTruthy();
  });

  it("bootstraps the tail from the newest window, renders it newest first, and says the chain is verified", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Audit");
    expect(vi.mocked(listAudit).mock.calls[0][0]).toBe("order=desc&limit=200");
    expect(rows()).toEqual(["4219", "4218", "4215", "4214", "4213", "4212", "4211"]);
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Chain verified" + chainVerified(HEAD)));
    expect(screen.getByRole("status").getAttribute("data-chain-line")).toBe("ok");
    expect(screen.getByText(loadedWords(9, HEAD))).toBeTruthy();
    expect(screen.getByText("7 rows shown")).toBeTruthy();
    expect(cell(4214, SEQ)).toBe("4214");
    expect(cell(4214, TIME)).toBe("10:45:01");
    expect(cell(4214, TYPE)).toBe("tool call");
    expect(cell(4219, TYPE)).toBe("admin change");
    expect(cell(4215, TYPE)).toBe("sentinel alert");
    // A refusal and a critical verdict wear the danger edge; an allowance does not.
    expect(document.querySelector("[data-seq=\"4214\"]")?.className).toContain("border-l-danger");
    expect(document.querySelector("[data-seq=\"4215\"]")?.className).toContain("border-l-danger");
    expect(document.querySelector("[data-seq=\"4218\"]")?.className).not.toContain("border-l-danger");
    // The refusal alone is tinted, on the stripe of an even row too.
    expect(document.querySelector("[data-seq=\"4214\"]")?.className).toContain("even:bg-danger-bg");
    expect(document.querySelector("[data-seq=\"4215\"]")?.className).not.toContain("bg-danger-bg");
    expect(document.querySelector("[data-seq=\"4218\"]")?.className).not.toContain("bg-danger-bg");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("fixes the column widths, so the table fits a 1280 px viewport and the headers stay put", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    expect(document.querySelector("table")?.className).toContain("table-fixed");
    expect([...document.querySelectorAll("colgroup col")].map((c) => (c as HTMLElement).style.width)).toEqual(["68px", "84px", "196px", "80px", "192px", "", ""]);
  });

  it.each([
    { seq: 4218, kind: "an allowance", tone: "ok", word: "allowed" },
    { seq: 4214, kind: "a refusal", tone: "danger", word: "denied" },
    { seq: 4213, kind: "a held call", tone: "warn", word: "needs approval" },
    { seq: 4211, kind: "an approval", tone: "ok", word: "approved" },
    { seq: 4215, kind: "a critical verdict", tone: "danger", word: "critical" },
  ])("shows the effect of $kind as a chip in its trust tone and leaves its row bright", async ({ seq, tone, word }) => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    const row = document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement;
    const chip = row.querySelector("[data-column=\"effect\"] [data-tone]") as HTMLElement;
    expect(chip.getAttribute("data-tone")).toBe(tone);
    expect(chip.textContent).toBe(word);
    expect(row.querySelector("[data-column=\"seq\"] div")?.className).not.toContain("text-muted-foreground");
    expect(row.querySelector("[data-column=\"what\"] div")?.className).not.toContain("text-muted-foreground");
  });

  it.each([
    { seq: 4219, kind: "an admin action" },
    { seq: 4212, kind: "a prompt" },
  ])("sets $kind, which decided nothing, back in the muted tone", async ({ seq }) => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    const row = document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement;
    expect(row.querySelector("[data-column=\"effect\"] [data-tone]")).toBeNull();
    expect(cell(seq, EFFECT)).toBe("");
    for (const column of ["seq", "what"]) expect(row.querySelector("[data-column=\"" + column + "\"] div")?.className).toContain("text-muted-foreground");
    const who = row.querySelector("[data-column=\"who\"] button") as HTMLElement;
    expect(who.className).toContain("text-muted-foreground");
    expect(who.className).not.toContain("text-link");
    // A decision beside it keeps the link tone on its name and leads with the call.
    const decided = document.querySelector("[data-seq=\"4214\"]") as HTMLElement;
    expect(decided.querySelector("[data-column=\"who\"] button")?.className).toContain("text-link");
    expect(decided.querySelector("[data-column=\"what\"] div")?.className).toContain("font-semibold");
  });

  it("counts the loaded records against the newest record it holds when the overview cannot be read", async () => {
    vi.mocked(overview).mockRejectedValue(failure("unreachable", 0, true));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await waitFor(() => expect(screen.getByText(loadedWords(9, 4219))).toBeTruthy());
  });

  it("renders the broken alert with the seq of the record that fails re-hashing", async () => {
    const altered = WINDOW.map((r) => (r.seq === 4214 ? { ...r, ce: r.ce.replace("rm -rf ./build", "rm -rf /") } : r));
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(new URLSearchParams(q).get("order") === "desc" ? altered.slice().reverse() : []));
    mount();
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(chainBroken(4214));
    expect(screen.queryByText(/Chain verified/)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Open 4214" }));
    const sheet = await screen.findByRole("dialog");
    expect(within(sheet).getByText("Not verified in this browser.")).toBeTruthy();
    expect(within(sheet).queryByText("Hash matches the loaded chain.")).toBeNull();
  });

  it("opens the record sheet on a row and keeps the row marked while it is open", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4214" });
    await userEvent.click(screen.getByRole("button", { name: "Open 4214" }));
    const sheet = await screen.findByRole("dialog");
    expect(within(sheet).getByRole("heading", { name: /Record 4214/ })).toBeTruthy();
    expect(document.querySelector("[data-seq=\"4214\"]")?.getAttribute("data-open")).toBe("true");
    // The open row wears the fill of the selected state in place of the tint.
    expect(document.querySelector("[data-seq=\"4214\"]")?.className).toContain("bg-accent-bg");
    expect(document.querySelector("[data-seq=\"4214\"]")?.className).not.toContain("bg-danger-bg");
  });

  it("renders an approval as its verdict and decider, and falls back to the rule id when a decision carries no reason", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4211" });
    expect(cell(4211, WHAT)).toBe("joe-java-developer-agent's assign role in midpoint approved by judy (policy rule iga-writes)");
    expect(cell(4211, EFFECT)).toBe("approved");
    expect(cell(4211, REASON)).toBe("reviewed the target, fine");
    expect(cell(4213, EFFECT)).toBe("needs approval");
    expect(cell(4213, REASON)).toBe("policy rule iga-writes");
    expect(cell(4214, EFFECT)).toBe("denied");
    expect(cell(4214, REASON)).toBe("Straza: destructive delete is refused for role dev");
  });

  it("renders a capture record as its reference row and never the text it witnessed", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4212" });
    expect(cell(4212, WHAT)).toBe("content 412 B · masked · 8f43c1a09b2e…");
    expect(document.body.textContent).not.toContain("AKIAIOSFODNN7EXAMPLE");
  });

  it("narrows the tail to the chosen lens, renders its note, and says so when the lens hides everything", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.click(screen.getByRole("combobox", { name: "Kind of record" }));
    await userEvent.click(screen.getByRole("option", { name: "Recording" }));
    expect(rows()).toEqual(["4212"]);
    expect(screen.getByText("One record per recorded prompt and reply, with its size and hash and never its text.")).toBeTruthy();
    await userEvent.click(screen.getByRole("combobox", { name: "Kind of record" }));
    await userEvent.click(screen.getByRole("option", { name: "Policy" }));
    expect(rows()).toEqual([]);
    expect(screen.getByText(/No loaded record of this kind/)).toBeTruthy();
  });

  // The Identity lens reads the chain's own identity type, which holds a
  // person cut off, let back in and a device enrolled. The admin change
  // that unlocked carol stays out of it.
  it("shows the identity records under the Identity lens and searches the chain for their type", async () => {
    const identity = chain(HEAD + 1, [
      { ce: { type: "straza.audit.identity", time: "2026-09-12T10:52:00Z", data: { action: "user.killed", user: USER_ID, origin: "admin", reason: "laptop lost", sessionsRevoked: 1 } }, username: "carol" },
    ], WINDOW[WINDOW.length - 1].hash);
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("order") === "desc" && !p.get("q")) return Promise.resolve(WINDOW.concat(identity).reverse());
      if (p.get("q")) return Promise.resolve(identity);
      return Promise.resolve([]);
    });
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: HEAD + 1 } });
    mount();
    await screen.findByRole("button", { name: "Open 4220" });
    await userEvent.click(screen.getByRole("combobox", { name: "Kind of record" }));
    await userEvent.click(screen.getByRole("option", { name: "Identity" }));
    expect(rows()).toEqual(["4220"]);
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "carol");
    await waitFor(() => expect(vi.mocked(listAuditPage).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=carol&type=straza.audit.identity")).toBe(true));
    await waitFor(() => expect(rows()).toEqual(["4220"]));
  });

  it("folds a run of identical rows into one and shows every row of the run when it is expanded", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4218" });
    expect(cell(4218, WHAT)).toContain("3 identical · Show");
    await userEvent.click(screen.getByRole("button", { name: "3 identical · Show" }));
    expect(rows()).toEqual(["4219", "4218", "4217", "4216", "4215", "4214", "4213", "4212", "4211"]);
    await userEvent.click(screen.getByRole("button", { name: "Hide" }));
    expect(rows()).toEqual(["4219", "4218", "4215", "4214", "4213", "4212", "4211"]);
  });

  it("asks for the window before the oldest record it holds and puts it in front", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4211" });
    await userEvent.click(screen.getByRole("button", { name: "Load older" }));
    await screen.findByRole("button", { name: "Open 4210" });
    expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "after=4010&limit=200")).toBe(true);
    expect(rows().slice(-3)).toEqual(["4210", "4209", "4208"]);
    await waitFor(() => expect(screen.getByText(loadedWords(12, HEAD))).toBeTruthy());
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("loads the start of a short chain once and offers no older records after seq 1", async () => {
    // Identical reads fold into one row, so the 250 records draw fast and the
    // counts below are what tell a duplicate apart.
    const short = chain(1, Array.from({ length: 250 }, () => read("2026-09-12T09:00:00Z")));
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: 250 } });
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("limit") === "1000") return Promise.resolve([]);
      if (p.get("order") === "desc") return Promise.resolve(short.slice(-200).reverse());
      const after = Number(p.get("after")), limit = Number(p.get("limit"));
      return Promise.resolve(short.filter((r) => r.seq > after).slice(0, limit));
    });
    mount();
    await waitFor(() => expect(screen.getByText(loadedWords(200, 250))).toBeTruthy());
    await userEvent.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(screen.getByText(loadedWords(250, 250))).toBeTruthy());
    expect(vi.mocked(listAudit).mock.calls.filter((c) => c[0].startsWith("after=") && !c[0].endsWith("limit=1000")).map((c) => c[0])).toEqual(["after=0&limit=50"]);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("status").textContent).toBe("Chain verified" + chainVerified(250));
    expect(screen.queryByRole("button", { name: "Load older" })).toBeNull();
  });

  it("drops an older window when a tail read trimmed the records it was read against", async () => {
    // Identical reads fold into one row, so the 2,305 records draw fast.
    const long = chain(1, Array.from({ length: 2305 }, () => read("2026-09-12T09:00:00Z")));
    let head = 2300;
    let answer!: (rows: AuditRow[]) => void;
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: head } });
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      const after = Number(p.get("after")), limit = Number(p.get("limit"));
      if (p.get("order") === "desc") return Promise.resolve(long.slice(head - 200, head).reverse());
      if (limit === 1000) return Promise.resolve(long.filter((r) => r.seq > after && r.seq <= head));
      if (after === 100) return new Promise((resolve) => { answer = resolve; });
      return Promise.resolve(long.filter((r) => r.seq > after).slice(0, limit));
    });
    mount();
    await waitFor(() => expect(screen.getByText(loadedWords(200, 2300))).toBeTruthy());
    for (let n = 400; n <= 2000; n += 200) {
      await userEvent.click(screen.getByRole("button", { name: "Load older" }));
      await waitFor(() => expect(screen.getByText(loadedWords(n, 2300))).toBeTruthy());
    }
    await userEvent.click(screen.getByRole("button", { name: "Load older" }));
    // Five records land while the older window is out, and the tail trims
    // the five oldest it held, the record the window was read against first.
    head = 2305;
    await waitFor(() => expect(screen.getByText(loadedWords(2000, 2305))).toBeTruthy(), { timeout: 3000 });
    answer(long.slice(100, 300));
    await new Promise((done) => setTimeout(done, 300));
    expect(screen.getByText(loadedWords(2000, 2305))).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  }, 20000);

  // A page the server cut at its size bound ends before the window does,
  // so Load older reads on from the last record it got until the window
  // reaches the oldest record held, and checks the join on what it joined.
  it.each<[string, AuditRow[], (after: number) => AuditRow[] | null, string[], number]>([
    ["joins a window that came in one full page after one read", OLDER, () => null, ["after=4010&limit=200"], 0],
    ["joins a window that came in two pages with no break", OLDER, (after) => (after === 4010 ? [OLDER[0]] : null), ["after=4010&limit=200", "after=4208&limit=2"], 0],
    ["joins a window that came in three pages with no break", OLDER, (after) => (after === 4010 ? [OLDER[0]] : after === 4208 ? [OLDER[1]] : null), ["after=4010&limit=200", "after=4208&limit=2", "after=4209&limit=1"], 0],
    ["raises the break at the oldest record held when the record before it is missing", [...OLDER.slice(0, 2), ...WINDOW], () => null, ["after=4010&limit=200", "after=4209&limit=1"], 4211],
  ])("%s", async (_name, chainHeld, cutAt, want, broken) => {
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("limit") === "1000") return Promise.resolve([]);
      if (p.get("order") === "desc") return Promise.resolve(WINDOW.slice().reverse());
      const after = Number(p.get("after")), limit = Number(p.get("limit"));
      return Promise.resolve(cutAt(after) || chainHeld.filter((r) => r.seq > after).slice(0, limit));
    });
    mount();
    await screen.findByRole("button", { name: "Open 4211" });
    await userEvent.click(screen.getByRole("button", { name: "Load older" }));
    await screen.findByRole("button", { name: "Open 4209" });
    expect(vi.mocked(listAudit).mock.calls.map((c) => c[0]).filter((q) => q.startsWith("after=") && !q.endsWith("limit=1000"))).toEqual(want);
    if (broken) {
      expect((await screen.findByRole("alert")).textContent).toBe(chainBroken(broken));
      expect(rows().slice(-2)).toEqual(["4209", "4208"]);
    } else {
      expect(rows().slice(-3)).toEqual(["4210", "4209", "4208"]);
      await waitFor(() => expect(screen.getByText(loadedWords(12, HEAD))).toBeTruthy());
      expect(screen.queryByRole("alert")).toBeNull();
    }
  });

  // A search page the server cut holds fewer rows than the window, and is
  // still not every match, so the status line counts the rows it holds.
  it.each<[string, AuditRow[], boolean, number]>([
    ["counts the rows of a search page the server cut", WINDOW.filter((r) => r.seq === 4213 || r.seq === 4214), true, 2],
    ["adds no count to a search page that holds every match", WINDOW.filter((r) => r.seq === 4213 || r.seq === 4214), false, 0],
    ["counts a full search window", chain(1, Array.from({ length: 200 }, () => read("2026-09-12T09:00:00Z"))).reverse(), false, 200],
  ])("%s", async (_name, hits, cut, shown) => {
    vi.mocked(listAuditPage).mockImplementation((q: string) => (new URLSearchParams(q).get("q") ? Promise.resolve({ rows: hits, cut }) : uncut(q)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "rm");
    await waitFor(() => expect(screen.getByRole("status").textContent).toBe("Whole-chain search" + searchLine("rm", "", "", shown)));
    expect(vi.mocked(listAuditPage).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=rm")).toBe(true);
  });

  it("switches to the server search on what is typed and on the effect, and returns to the tail when both are cleared", async () => {
    const hit = WINDOW.filter((r) => r.seq === 4214);
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, hit)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    const box = screen.getByRole("textbox", { name: "Search the chain" });
    await userEvent.type(box, "rm -rf");
    await waitFor(() => expect(rows()).toEqual(["4214"]));
    expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=rm%20-rf")).toBe(true);
    expect(screen.getByRole("status").textContent).toBe("Whole-chain search" + searchLine("rm -rf", "", "", 0));
    expect(screen.getByRole("status").getAttribute("data-chain-line")).toBe("unknown");
    expect(screen.queryByText(/Chain verified/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Load older" })).toBeNull();
    expect(screen.getByText("1 match")).toBeTruthy();

    await userEvent.click(screen.getByRole("button", { name: "Denied" }));
    await waitFor(() => expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=rm%20-rf&effect=deny")).toBe(true));
    expect(screen.getByRole("button", { name: "Denied" }).getAttribute("aria-pressed")).toBe("true");

    await userEvent.click(screen.getByRole("button", { name: "Any outcome" }));
    await userEvent.clear(box);
    await waitFor(() => expect(rows()).toEqual(["4219", "4218", "4215", "4214", "4213", "4212", "4211"]));
    expect(screen.getByRole("status").textContent).toBe("Chain verified" + chainVerified(HEAD));
  });

  it("renders each record of how a gateway call ended as its own row, with its outcome, duration and error class", async () => {
    const call = { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", ruleId: "allow-billing-reads", setName: "finance", snapshot: "sha256:44f0be1c" };
    const ended = (time: string, end: Record<string, unknown>): Seed => ({ ce: { type: "straza.audit.mcp", time, data: { ...call, event: "tool.post", call: "019a54d2-7e31-7c40-8d11-2a3b4c5d6f01", ...end } }, username: JOE });
    const hits = chain(5001, [
      { ce: { type: "straza.audit.mcp", time: "2026-11-29T10:00:00Z", data: { ...call, event: "tool.pre", effect: "allow" } }, username: JOE },
      ended("2026-11-29T10:00:01Z", { outcome: "ok", durationMs: 212 }),
      ended("2026-11-29T10:00:02Z", { outcome: "tool_error", durationMs: 9999 }),
      ended("2026-11-29T10:00:33Z", { outcome: "timeout", durationMs: 30000 }),
      ended("2026-11-29T10:00:34Z", { outcome: "error", durationMs: 48, errorClass: "credential_rejected" }),
      ended("2026-11-29T10:00:35Z", { outcome: "unknown", durationMs: 10000, errorClass: "no_answer" }),
    ]).reverse();
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, hits)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "get_invoice");
    await waitFor(() => expect(rows()).toEqual(["5006", "5005", "5004", "5003", "5002", "5001"]));
    const part = (seq: number, index: number, attr: string) => (document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement).children[index].querySelector("[" + attr + "]") as HTMLElement | null;
    for (const [seq, word, tone, duration, cls] of [
      [5002, "ok", "ok", "212 ms", null],
      [5003, "tool error", "warn", "9,999 ms", null],
      [5004, "timeout", "warn", "30.0 s", null],
      [5005, "error", "danger", "48 ms", "credential rejected"],
      [5006, "unknown", "warn", "10.0 s", "no answer"],
    ] as const) {
      expect(part(seq, EFFECT, "data-call-outcome")?.textContent).toBe(word);
      expect(part(seq, EFFECT, "data-call-outcome")?.getAttribute("data-tone")).toBe(tone);
      expect(part(seq, EFFECT, "data-duration")?.textContent).toBe(duration);
      expect(part(seq, EFFECT, "data-duration")?.className).toContain("rounded-pill");
      expect(part(seq, REASON, "data-error-class")?.textContent ?? null).toBe(cls);
      expect(cell(seq, REASON)).toBe(cls ?? "");
      expect(cell(seq, WHAT)).toBe("mcp.call billing-api.get_invoice");
      // A call's end is no decision, so even an error wears no refusal edge or tint.
      expect(document.querySelector("[data-seq=\"" + seq + "\"]")?.className).not.toMatch(/border-l-danger|bg-danger-bg/);
    }
    expect(cell(5001, EFFECT)).toBe("allowed");
    expect(part(5001, EFFECT, "data-call-outcome")).toBeNull();
  });

  it("ends the Outcome cell of a call's end with the HTTP status a REST API answered, and nothing new without one", async () => {
    const call = { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", tool: "mcp.call", app: "invoices", toolName: "invoices_get", ruleId: "allow-invoices", setName: "finance", snapshot: "sha256:44f0be1c" };
    const ended = (time: string, end: Record<string, unknown>): Seed => ({ ce: { type: "straza.audit.mcp", time, data: { ...call, event: "tool.post", call: "019a54d2-7e31-7c40-8d11-2a3b4c5d6f09", ...end } }, username: JOE });
    const hits = chain(6001, [
      ended("2026-11-29T10:00:01Z", { outcome: "ok", durationMs: 96, httpStatus: 200 }),
      ended("2026-11-29T10:00:02Z", { outcome: "tool_error", durationMs: 51, httpStatus: 404 }),
      ended("2026-11-29T10:00:03Z", { outcome: "error", durationMs: 184, errorClass: "rate_limited", httpStatus: 429 }),
      ended("2026-11-29T10:00:04Z", { outcome: "ok", durationMs: 96 }),
      ended("2026-11-29T10:00:05Z", { outcome: "ok", durationMs: 96, httpStatus: 201 }),
    ]).reverse();
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, hits)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "invoices_get");
    // Two ends that differ only in their status stay two rows.
    await waitFor(() => expect(rows()).toEqual(["6005", "6004", "6003", "6002", "6001"]));
    for (const [seq, text, http] of [
      [6001, "ok96 msHTTP 200", "HTTP 200"],
      [6002, "tool error51 msHTTP 404", "HTTP 404"],
      [6003, "error184 msHTTP 429", "HTTP 429"],
      [6004, "ok96 ms", null],
      [6005, "ok96 msHTTP 201", "HTTP 201"],
    ] as const) {
      expect(cell(seq, EFFECT)).toBe(text);
      const pill = (document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement).children[EFFECT].querySelector("[data-http-status]") as HTMLElement | null;
      expect(pill?.textContent ?? null).toBe(http);
      if (pill) {
        expect(pill.className).toContain("rounded-pill");
        expect(pill.previousElementSibling?.hasAttribute("data-duration")).toBe(true);
        expect(pill.nextElementSibling).toBeNull();
      }
    }
  });

  // A gateway call as its allow record under its CloudEvents id, and the
  // record of how it ended, which names that id in call.
  const GATEWAY = { session: SESSION, user: USER_ID, harness: "claude-code/2.1.0", tool: "mcp.call", app: "billing-api", toolName: "get_invoice", ruleId: "allow-billing-reads", setName: "finance", snapshot: "sha256:44f0be1c" };
  const CALLS = ["019a54d2-0001-7c40-8d11-2a3b4c5d6f01", "019a54d2-0002-7c40-8d11-2a3b4c5d6f01", "019a54d2-0003-7c40-8d11-2a3b4c5d6f01", "019a54d2-0004-7c40-8d11-2a3b4c5d6f01", "019a54d2-0005-7c40-8d11-2a3b4c5d6f01"];
  const allowSeed = (id: string, args = "{\"invoice\":\"INV-1\"}"): Seed => ({ ce: { id, type: "straza.audit.mcp", time: "2026-11-29T10:00:00Z", data: { ...GATEWAY, event: "tool.pre", arguments: args, effect: "allow", reason: "allowed by role access" } }, username: JOE });
  const endSeed = (call: string, end: Record<string, unknown>): Seed => ({ ce: { id: call.replace("7c40", "7e00"), type: "straza.audit.mcp", time: "2026-11-29T10:00:01Z", data: { ...GATEWAY, event: "tool.post", call, ...end } }, username: JOE });
  // inCell reads the element of one cell that carries attr.
  const inCell = (seq: number, index: number, attr: string) => (document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement).children[index].querySelector("[" + attr + "]") as HTMLElement | null;

  // JOINED is a call that ended ok and a call whose end failed, as the
  // search for the tool answers them.
  const JOINED = chain(5001, [
    allowSeed(CALLS[0]),
    endSeed(CALLS[0], { outcome: "ok", durationMs: 42 }),
    allowSeed(CALLS[1], "{\"invoice\":\"INV-2\"}"),
    endSeed(CALLS[1], { outcome: "error", durationMs: 66, errorClass: "credential_rejected" }),
  ]).reverse();

  it("shows a call that ended ok as one row with its duration beside the allowed chip, and keeps the end of a failed call as a row", async () => {
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("effect") === "allow") return Promise.resolve(JOINED.filter((r) => r.ce.includes("\"effect\":\"allow\"")));
      return Promise.resolve(serve(q, JOINED));
    });
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "get_invoice");
    await waitFor(() => expect(rows()).toEqual(["5004", "5003", "5001"]));
    expect(screen.getByText("3 matches")).toBeTruthy();
    // The call that worked: the allowed chip and its wait, and no ok chip.
    expect(cell(5001, EFFECT)).toBe("allowed42 ms");
    expect(inCell(5001, EFFECT, "data-outcome")?.getAttribute("data-tone")).toBe("ok");
    expect(inCell(5001, EFFECT, "data-duration")?.className).toContain("rounded-pill");
    expect(inCell(5001, EFFECT, "data-call-outcome")).toBeNull();
    // The call that failed: its allow row unjoined, its end on a row of its own.
    expect(cell(5003, EFFECT)).toBe("allowed");
    expect(inCell(5003, EFFECT, "data-duration")).toBeNull();
    expect(inCell(5004, EFFECT, "data-call-outcome")?.textContent).toBe("error");
    expect(inCell(5004, EFFECT, "data-duration")?.textContent).toBe("66 ms");
    expect(inCell(5004, REASON, "data-error-class")?.textContent).toBe("credential rejected");
    // Who is the same link on the end's row as on every other row.
    const who = inCell(5004, WHO, "data-slot") as HTMLElement;
    expect(who.textContent).toBe(JOE);
    expect(who.className).toContain("text-link");
    expect(who.className).not.toContain("text-muted-foreground");

    // An outcome filter that leaves only allow rows joins nothing.
    await userEvent.click(screen.getByRole("button", { name: "Allowed" }));
    await waitFor(() => expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=get_invoice&effect=allow")).toBe(true));
    await waitFor(() => expect(rows()).toEqual(["5003", "5001"]));
    expect(cell(5001, EFFECT)).toBe("allowed");
    expect(inCell(5001, EFFECT, "data-duration")).toBeNull();
  });

  it("ends an allow row that took over a REST API call's ok end with that end's HTTP status", async () => {
    const records = chain(5001, [allowSeed(CALLS[0]), endSeed(CALLS[0], { outcome: "ok", durationMs: 42, httpStatus: 200 })]).reverse();
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, records)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "get_invoice");
    await waitFor(() => expect(rows()).toEqual(["5001"]));
    expect(cell(5001, EFFECT)).toBe("allowed42 msHTTP 200");
    expect(inCell(5001, EFFECT, "data-http-status")?.className).toContain("rounded-pill");
  });

  it("opens the end of a call from its allow record's sheet, and the allow record from the end's", async () => {
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, JOINED)));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.type(screen.getByRole("textbox", { name: "Search the chain" }), "get_invoice");
    await userEvent.click(await screen.findByRole("button", { name: "Open 5001" }));
    const sheet = await screen.findByRole("dialog");
    expect(within(sheet).getByRole("heading", { name: "Record 5001 MCP call" })).toBeTruthy();
    const facts = () => [...sheet.querySelectorAll("[data-facts] dt")].map((dt) => [dt.textContent, (dt.nextElementSibling as HTMLElement).textContent]);
    expect(facts()).toEqual([["Harness", "claude-code/2.1.0"], ["Outcome", "ok"], ["Duration", "42 ms"], ["Call end", "5002"]]);
    await userEvent.click(within(sheet).getByRole("button", { name: "5002" }));
    await waitFor(() => expect(within(sheet).getByRole("heading", { name: "Record 5002 MCP call" })).toBeTruthy());
    expect(facts()).toEqual([["Outcome", "ok"], ["Duration", "42 ms"], ["Call", "5001"]]);
    const back = within(sheet).getByRole("button", { name: "5001" });
    expect(back.getAttribute("title")).toBe(CALLS[0]);
    await userEvent.click(back);
    await waitFor(() => expect(within(sheet).getByRole("heading", { name: "Record 5001 MCP call" })).toBeTruthy());

    // The end of the failed call opens its allow record too, which took over no end.
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await userEvent.click(screen.getByRole("button", { name: "Open 5004" }));
    const failed = await screen.findByRole("dialog");
    await userEvent.click(within(failed).getByRole("button", { name: "5003" }));
    await waitFor(() => expect(within(failed).getByRole("heading", { name: "Record 5003 MCP call" })).toBeTruthy());
    expect([...failed.querySelectorAll("[data-facts] dt")].map((dt) => dt.textContent)).toEqual(["Harness"]);
  });

  it("folds five identical calls that worked into one row with the newest call's wait, and opens each with its own", async () => {
    let blob: Blob | null = null;
    Object.defineProperty(URL, "createObjectURL", { configurable: true, value: (b: Blob) => { blob = b; return "#"; } });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: () => {} });
    const waits = [42, 0, 1, 4, 2];
    const records = chain(1, waits.flatMap((ms, i) => [allowSeed(CALLS[i]), endSeed(CALLS[i], { outcome: "ok", durationMs: ms })]));
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: 10 } });
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(new URLSearchParams(q).get("order") === "desc" ? records.slice().reverse() : []));
    mount();
    await screen.findByRole("button", { name: "Open 9" });
    expect(rows()).toEqual(["9"]);
    expect(cell(9, WHAT)).toContain("5 identical · Show");
    expect(cell(9, EFFECT)).toBe("allowed2 ms");
    expect(screen.getByText("1 row shown")).toBeTruthy();
    expect(screen.getByText(loadedWords(10, 10))).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "5 identical · Show" }));
    expect(rows()).toEqual(["9", "7", "5", "3", "1"]);
    expect(["9", "7", "5", "3", "1"].map((seq) => cell(Number(seq), EFFECT))).toEqual(["allowed2 ms", "allowed4 ms", "allowed1 ms", "allowed0 ms", "allowed42 ms"]);
    // The export reads the records, each end on its own line.
    await userEvent.click(screen.getByRole("button", { name: "Export loaded rows" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "CSV" }));
    await waitFor(() => expect(blob).not.toBeNull());
    const lines = (await (blob as unknown as Blob).text()).trim().split("\n");
    expect(lines.slice(1).map((l) => l.split(",")[0])).toEqual(["10", "9", "8", "7", "6", "5", "4", "3", "2", "1"]);
  });

  // NAMED is one record of each kind that decided nothing and that the table
  // names, linked from seq 1.
  const NAMED = chain(1, [
    { ce: { type: "straza.audit.authn", time: "2026-11-29T07:15:22Z", data: { action: "login", outcome: "failure", reason: "session token rejected", via: "session-token" } } },
    { ce: { type: "straza.audit.authn", time: "2026-11-29T08:40:00Z", data: { action: "session.end", outcome: "revoked-self", reason: "revoked by session owner (logout)", userId: USER_ID } }, username: "alice" },
    { ce: { type: "straza.audit.admin", time: "2026-11-29T09:59:56Z", data: { action: "scim.refused", actor: "midpoint", actorVia: "api-token", httpStatus: 403, reason: "Straza did not accept this agent.", route: "PATCH /scim/v2/Users/{id}" } }, username: "midpoint" },
    { ce: { type: "straza.audit.admin", time: "2026-11-29T03:10:36Z", data: { action: "entra.read.stale", reason: "Straza got no answer from graph.microsoft.com." } } },
    { ce: { type: "straza.audit.admin", time: "2026-11-29T07:10:00Z", data: { action: "roles.assign", actor: "alice", actorVia: "session", origin: "admin", role: "notes-tools", user: USER_ID } }, username: "alice" },
    { ce: { type: "straza.audit.mcp", time: "2026-11-29T09:51:07Z", data: { session: SESSION, user: USER_ID, event: "tools.list", app: "midpoint", tool: "", toolName: "", effect: "allow", ruleId: "", setName: "", reason: "catalog served", count: 26 } }, username: JOE },
    { ce: { type: "straza.audit.tool", time: "2026-11-26T21:18:25Z", data: { event: "audit.dropped", droppedRecords: 2, reason: "The Straza background service on this machine lost 2 audit records of this user before they reached strazad.", user: USER_ID } }, username: JOE },
    { ce: { type: "straza.audit.admin", time: "2026-11-07T16:48:53Z", data: { action: "apps.objects.list", app: "objects-demo", count: 10, joined: 10, left: 0, outcome: "ok", target: "0198b2c1-eeee-7f00-8e12-3c4d5e6f7a81", tool: "repo_list", type: "repo", version: 1 } } },
    { ce: { type: "straza.audit.admin", time: "2026-11-20T03:39:39Z", data: { action: "entra.sponsor.unresolved", state: "none", reason: "Entra lists no sponsor for this agent.", user: USER_ID, username: "entra-agent" } }, username: "entra-agent" },
  ]).map((r) => (r.seq === 5 ? { ...r, about: JOE } : r));

  it("names what a record that decided nothing did, how it went, and who acted, and mutes only what went well", async () => {
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: 9 } });
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(new URLSearchParams(q).get("order") === "desc" ? NAMED.slice().reverse() : []));
    mount();
    await screen.findByRole("button", { name: "Open 9" });
    expect(rows()).toEqual(["9", "8", "7", "6", "5", "4", "3", "2", "1"]);
    const row = (seq: number) => document.querySelector("[data-seq=\"" + seq + "\"]") as HTMLElement;
    const chip = (seq: number) => row(seq).querySelector("[data-column=\"effect\"] [data-tone]") as HTMLElement | null;
    const muted = (seq: number) => (row(seq).querySelector("[data-column=\"seq\"] div") as HTMLElement).className.includes("text-muted-foreground");
    const names = (seq: number) => [...row(seq).querySelectorAll("[data-column=\"what\"] [data-name]")].map((e) => e.textContent);
    // A sign-in that failed: its words, a danger chip, and a bright row.
    expect([cell(1, TYPE), cell(1, WHAT), cell(1, WHO)]).toEqual(["sign-in", "Sign-in failed", "none"]);
    expect([chip(1)?.textContent, chip(1)?.getAttribute("data-tone")]).toEqual(["failed", "danger"]);
    expect(chip(1)?.className).toContain("min-w-15");
    expect(muted(1)).toBe(false);
    // A session its owner ended: a session, its end in plain words, and muted.
    expect([cell(2, TYPE), cell(2, WHAT), cell(2, EFFECT)]).toEqual(["session", "Session ended", "signed out"]);
    expect(chip(2)).toBeNull();
    expect(muted(2)).toBe(true);
    // A refused SCIM write stands out with its chip.
    expect([chip(3)?.textContent, chip(3)?.getAttribute("data-tone")]).toEqual(["refused", "danger"]);
    expect(muted(3)).toBe(false);
    // Entra's sync acted on a record with no actor, and Entra is no user to filter by.
    expect(cell(4, WHO)).toBe("Entra");
    expect(row(4).querySelector("[data-column=\"who\"] button")).toBeNull();
    expect([cell(4, WHAT), cell(4, EFFECT)]).toEqual(["Could not read Entra", ""]);
    // A role assigned names the role and the user it went to.
    expect(names(5)).toEqual(["notes-tools", JOE]);
    expect(row(5).querySelector("[data-column=\"what\"] [data-name]")?.className).toContain("border-border");
    // A tool list read names its server and counts the tools, and says nothing an allow does not.
    expect(names(6)).toEqual(["midpoint"]);
    expect(row(6).querySelector("[data-column=\"what\"] [data-count]")?.textContent).toBe("26 tools");
    expect(row(6).querySelector("[data-column=\"what\"] [data-count]")?.className).toContain("rounded-pill");
    expect(cell(6, REASON)).toBe("");
    // A client's lost records stand out.
    expect([cell(7, TYPE), cell(7, WHAT)]).toEqual(["audit loss", "Audit records lost"]);
    expect(muted(7)).toBe(false);
    // An object listing reads as its label and its server, with no listing tool before it.
    expect(cell(8, WHAT)).toBe("Read an MCP server's object listobjects-demo");
    expect(names(8)).toEqual(["objects-demo"]);
    // An Entra action whose record names its user keeps that user as Who.
    expect(cell(9, WHO)).toBe("entra-agent");
    expect(row(9).querySelector("[data-column=\"who\"] button")).not.toBeNull();
    // The sheet's title says the type the row says.
    await userEvent.click(screen.getByRole("button", { name: "Open 2" }));
    expect(within(await screen.findByRole("dialog")).getByRole("heading", { name: "Record 2 session" })).toBeTruthy();
  });

  it("joins an end that went ok to its allow row once the older window holds the allow row", async () => {
    const records = chain(1, [allowSeed(CALLS[0]), read("2026-11-29T10:00:00Z"), endSeed(CALLS[0], { outcome: "ok", durationMs: 42 })]);
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: 3 } });
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("limit") === "1000") return Promise.resolve([]);
      if (p.get("order") === "desc") return Promise.resolve(records.slice(1).reverse());
      const after = Number(p.get("after")), limit = Number(p.get("limit"));
      return Promise.resolve(records.filter((r) => r.seq > after).slice(0, limit));
    });
    mount();
    await screen.findByRole("button", { name: "Open 3" });
    expect(rows()).toEqual(["3", "2"]);
    expect(inCell(3, EFFECT, "data-call-outcome")?.textContent).toBe("ok");
    await userEvent.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(rows()).toEqual(["2", "1"]));
    expect(cell(1, EFFECT)).toBe("allowed42 ms");
    expect(screen.getByText(loadedWords(3, 3))).toBeTruthy();
  });

  it("sets the user filter from a name in the Who column and sends it to the server", async () => {
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, WINDOW.filter((r) => r.seq === 4219))));
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    expect(cell(4215, WHO)).toBe("none");
    await userEvent.click(screen.getByRole("button", { name: "alice" }));
    await waitFor(() => expect(rows()).toEqual(["4219"]));
    expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&user=alice")).toBe(true);
    expect(screen.getByRole("button", { name: "Clear the user filter" })).toBeTruthy();
    expect(screen.getByRole("status").textContent).toBe("Whole-chain search" + searchLine("", "", "alice", 0));
  });

  it("revokes the session a critical sentinel flagged, and leaves the refusal on the confirm when the server refuses", async () => {
    vi.mocked(revokeSession).mockRejectedValueOnce(failure("session 0199cf12 is already revoked", 409));
    mount();
    await screen.findByRole("button", { name: "Open 4215" });
    expect(cell(4215, WHAT)).toBe("burst-deny sentinel alert · 9 records of evidence");
    await userEvent.click(screen.getByRole("button", { name: "Revoke session" }));
    const ask = await screen.findByRole("alertdialog");
    expect(within(ask).getByRole("heading", { name: "Revoke session?" })).toBeTruthy();
    expect(ask.textContent).toContain(revokeBody(SESSION));

    await userEvent.click(within(ask).getByRole("button", { name: "Revoke session" }));
    const refusal = await within(ask).findByRole("alert");
    expect(refusal.textContent).toBe("Revoke session refused: session 0199cf12 is already revoked. Fix what it names, then try again.");
    expect(screen.queryByText("session revoked")).toBeNull();

    await userEvent.click(within(ask).getByRole("button", { name: "Revoke session" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(revokeSession).toHaveBeenLastCalledWith(SESSION);
    expect(cell(4215, REASON)).toBe("9 refusals in 60 s in one sessionsession revoked");
  });

  it("opens on the subject a preset names, in server search", async () => {
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, WINDOW.filter((r) => r.seq === 4214))));
    render(<TooltipProvider><Audit preset={{ user: JOE, session: SESSION }} /></TooltipProvider>);
    await waitFor(() => expect(rows()).toEqual(["4214"]));
    expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=" + SESSION + "&user=" + JOE)).toBe(true);
    expect(screen.getByRole("button", { name: "Clear the user filter" })).toBeTruthy();
  });

  it("opens on the search for one policy's decisions that the policy page hands it", async () => {
    vi.mocked(listAudit).mockImplementation((q: string) => Promise.resolve(serve(q, WINDOW.filter((r) => r.seq === 4214))));
    render(<TooltipProvider><Audit preset={{ q: policyQuery("dev-guardrails") }} /></TooltipProvider>);
    await waitFor(() => expect(rows()).toEqual(["4214"]));
    expect(vi.mocked(listAudit).mock.calls.some((c) => c[0] === "order=desc&limit=200&q=" + encodeURIComponent('"setName":"dev-guardrails"'))).toBe(true);
    expect((screen.getByRole("textbox", { name: "Search the chain" }) as HTMLInputElement).value).toBe('"setName":"dev-guardrails"');
  });

  it.each<[string, AuditRow, string]>([
    ["verified when the checked tail holds it", WINDOW[3], "ok"],
    ["unchecked when it lies before the loaded tail", chain(4100, [read("2026-09-12T09:00:00Z")])[0], "unknown"],
  ])("opens the record a preset seq names in the sheet, %s", async (_name, record, check) => {
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      return Promise.resolve(p.get("limit") === "1" && p.get("after") === String(record.seq - 1) ? [record] : serve(q));
    });
    render(<TooltipProvider><Audit preset={{ seq: record.seq }} /></TooltipProvider>);
    const sheet = await screen.findByRole("dialog");
    expect(within(sheet).getByRole("heading", { name: new RegExp("Record " + record.seq) })).toBeTruthy();
    // The sheet reads unchecked until the tail has loaded, so the mark is
    // read only once the newest record of the window is on screen.
    await waitFor(() => expect(document.querySelector("[data-seq=\"4219\"]")).not.toBeNull());
    expect(sheet.querySelector("[data-chain-check]")?.getAttribute("data-chain-check")).toBe(check);
  });

  it("says the record is gone when a preset seq names none, and opens no sheet", async () => {
    render(<TooltipProvider><Audit preset={{ seq: 4100 }} /></TooltipProvider>);
    await waitFor(() => expect(vi.mocked(notify.failed)).toHaveBeenCalledWith(recordMissing(4100)));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("keeps the rows on screen and says what failed when a reload cannot reach strazad", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    vi.mocked(listAudit).mockRejectedValueOnce(failure("unreachable", 0, true));
    await userEvent.click(screen.getByRole("button", { name: "Reload the chain" }));
    await waitFor(() => expect(document.querySelector("[data-fetch-error]")?.textContent).toContain("The audit chain could not be read because Straza did not answer."));
    expect(rows()).toEqual(["4219", "4218", "4215", "4214", "4213", "4212", "4211"]);
  });

  it("exports the rows on screen as CSV, with the header and one line per row", async () => {
    let blob: Blob | null = null;
    Object.defineProperty(URL, "createObjectURL", { configurable: true, value: (b: Blob) => { blob = b; return "#"; } });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: () => {} });
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    await userEvent.click(screen.getByRole("button", { name: "Export loaded rows" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "CSV" }));
    await waitFor(() => expect(blob).not.toBeNull());
    const text = await (blob as unknown as Blob).text();
    const lines = text.trim().split("\n");
    // Every record the lens leaves on screen, unfolded, newest first.
    expect(lines.length).toBe(10);
    expect(lines[0]).toBe("seq,time,user,session,type,effect,what,reason");
    expect(lines[1]).toBe("4219,2026-09-12T10:51:07Z,alice,,straza.audit.admin,,user.unlock carol,");
    expect(lines[2]).toBe("4218,2026-09-12T10:49:52Z," + JOE + "," + SESSION + ",straza.audit.tool,allow,src/main/java/Billing.java,policy rule dev-reads");
    expect(lines[9]).toBe("4211,2026-09-12T10:31:45Z," + JOE + ",,straza.audit.approval,approved,joe-java-developer-agent's assign role in midpoint approved by judy (policy rule iga-writes),\"reviewed the target, fine\"");
  });

  // CHANGES are an admin, an identity and a policy record that carry a
  // dotted action, and a gateway call to a server named policy, linked
  // after the window.
  const CHANGES = chain(HEAD + 1, [
    { ce: { type: "straza.audit.admin", time: "2026-09-12T10:52:00Z", data: { action: "user.killed", user: USER_ID } }, username: "alice" },
    { ce: { type: "straza.identity", time: "2026-09-12T10:52:01Z", data: { action: "identity.created", user: USER_ID } }, username: "alice" },
    { ce: { type: "straza.policy", time: "2026-09-12T10:52:02Z", data: { action: "policy.activate" } }, username: "alice" },
    { ce: { type: "straza.audit.mcp", time: "2026-09-12T10:52:03Z", data: { session: SESSION, user: USER_ID, app: "policy", toolName: "delete", effect: "allow", ruleId: "dev-reads", setName: "dev-guardrails" } }, username: JOE },
  ], WINDOW[WINDOW.length - 1].hash);

  it("reads a change's action and type in words, keeps a call as recorded, and exports both raw", async () => {
    let blob: Blob | null = null;
    Object.defineProperty(URL, "createObjectURL", { configurable: true, value: (b: Blob) => { blob = b; return "#"; } });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: () => {} });
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("order") === "desc") return Promise.resolve(WINDOW.concat(CHANGES).reverse());
      return Promise.resolve([]);
    });
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: HEAD + 4 } });
    mount();
    await screen.findByRole("button", { name: "Open 4223" });
    expect(cell(4220, WHAT)).toBe("Cut off a user's access");
    expect(cell(4221, WHAT)).toBe("Created a user");
    expect(cell(4222, WHAT)).toBe("Turned on a policy");
    expect(cell(4223, WHAT)).toBe("policy.delete");
    expect([4220, 4221, 4222, 4223].map((seq) => cell(seq, TYPE))).toEqual(["admin change", "identity change", "policy change", "MCP call"]);
    await userEvent.click(screen.getByRole("button", { name: "Export loaded rows" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "CSV" }));
    await waitFor(() => expect(blob).not.toBeNull());
    const lines = (await (blob as unknown as Blob).text()).trim().split("\n");
    expect(lines.slice(1, 5)).toEqual([
      "4223,2026-09-12T10:52:03Z," + JOE + "," + SESSION + ",straza.audit.mcp,allow,policy.delete,policy rule dev-reads",
      "4222,2026-09-12T10:52:02Z,alice,,straza.policy,,policy.activate,",
      "4221,2026-09-12T10:52:01Z,alice,,straza.identity,,identity.created,",
      "4220,2026-09-12T10:52:00Z,alice,,straza.audit.admin,,user.killed,",
    ]);
  });

  it("titles the record sheet with the record's type in words", async () => {
    mount();
    await userEvent.click(await screen.findByRole("button", { name: "Open 4219" }));
    const sheet = await screen.findByRole("dialog");
    expect(within(sheet).getByRole("heading", { name: "Record 4219 admin change" })).toBeTruthy();
  });

  it("keeps the Action and Reason columns room with a floor, so a narrow window scrolls the table", async () => {
    mount();
    await screen.findByRole("button", { name: "Open 4219" });
    expect((document.querySelector("table") as HTMLElement).style.minWidth).toBe("1000px");
  });
});

// The live tail on fake timers, so each read and each step of the reveal is
// told apart. tick moves the clock. until waits in real time for the work no
// timer drives: a mocked read and WebCrypto's re-hashing of what it answered.
const realTimeout = setTimeout;
const tick = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const until = async (ok: () => boolean) => {
  for (let i = 0; i < 300 && !ok(); i++) await act(async () => { await new Promise((done) => realTimeout(done, 10)); });
};
// loaded waits until the window holds n records, counted from seq 4211.
const loaded = (n: number) => until(() => !!screen.queryByText(loadedWords(n, HEAD - 9 + n)));

// batch is n distinct reads that link to the newest record of the window,
// so no two of them fold into one row.
const batch = (n: number) => chain(HEAD + 1, Array.from({ length: n }, (_, i): Seed => (
  { ce: { type: "straza.audit.tool", time: "2026-09-12T10:52:00Z", data: { session: SESSION, user: USER_ID, tool: "read", paths: ["src/File" + i + ".java"], effect: "allow", ruleId: "dev-reads" } }, username: JOE }
)), WINDOW[WINDOW.length - 1].hash);

// tailServes answers the first read after the window with the batch and
// every later one with nothing new.
const tailServes = (fresh: AuditRow[]) => vi.mocked(listAudit).mockImplementation((q: string) => {
  const after = new URLSearchParams(q).get("after");
  if (after === String(HEAD) && new URLSearchParams(q).get("limit") === "1000") return Promise.resolve(fresh);
  return Promise.resolve(serve(q));
});

const reads = (prefix: string) => vi.mocked(listAudit).mock.calls.filter((c) => c[0].startsWith(prefix)).length;
// arrived counts the rows of the batch that are on screen.
const arrived = () => rows().filter((seq) => Number(seq) > HEAD).length;

describe("the Audit tail", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.mocked(listAudit).mockReset().mockImplementation((q: string) => Promise.resolve(serve(q)));
    vi.mocked(listAuditPage).mockReset().mockImplementation(uncut);
    vi.mocked(listUsers).mockResolvedValue({ items: [], next_cursor: "" });
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: HEAD } });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("reads the tail every second and a search every three seconds", async () => {
    mount();
    await loaded(9);
    expect(rows()[0]).toBe("4219");
    expect(screen.getByRole("status").getAttribute("title")).toBe("Every loaded record was re-hashed in this browser and linked to its predecessor.");
    expect(reads("after=")).toBe(0);
    await tick(999);
    expect(reads("after=")).toBe(0);
    await tick(1);
    expect(reads("after=4219&limit=1000")).toBe(1);
    await tick(1000);
    expect(reads("after=4219&limit=1000")).toBe(2);

    // A search stops the tail reads and is read again every three seconds.
    fireEvent.click(screen.getByRole("button", { name: "Denied" }));
    await until(() => !!screen.queryByText("No record in the chain matches this search."));
    expect(reads("order=desc&limit=200&effect=deny")).toBe(1);
    await tick(2999);
    expect(reads("order=desc&limit=200&effect=deny")).toBe(1);
    await tick(1);
    expect(reads("order=desc&limit=200&effect=deny")).toBe(2);
    expect(reads("after=")).toBe(2);
  });

  it("commits nothing while the tail reads find nothing new", async () => {
    let commits = 0;
    render(<TooltipProvider><React.Profiler id="audit" onRender={() => { commits++; }}><Audit /></React.Profiler></TooltipProvider>);
    await loaded(9);
    await tick(1000);
    const before = commits;
    await tick(5000);
    expect(reads("after=4219&limit=1000")).toBe(6);
    expect(commits).toBe(before);
  });

  it("quotes the time of the last read that answered when a later tail read fails", async () => {
    vi.setSystemTime(new Date("2026-09-12T10:52:00Z"));
    mount();
    await loaded(9);
    await tick(3000);
    const answered = new Date();
    vi.mocked(listAudit).mockRejectedValue(failure("unreachable", 0, true));
    await tick(1000);
    await until(() => !!document.querySelector("[data-fetch-error]"));
    expect(document.querySelector("[data-fetch-error]")?.textContent).toContain("Last good read: " + absTime(answered.toISOString()).slice(11) + ".");
    expect(answered.getTime() - new Date("2026-09-12T10:52:00Z").getTime()).toBeGreaterThanOrEqual(3000);
  });

  it.each([
    { n: 4, step: 1, gap: 250 },
    { n: 25, step: 3, gap: 100 },
    { n: 120, step: 12, gap: 100 },
  ])("reveals a batch of $n records $step at a time and ends inside one tail interval", async ({ n, step, gap }) => {
    tailServes(batch(n));
    mount();
    await loaded(9);
    await tick(1000);
    await loaded(9 + n);
    // The batch is checked and counted when it lands. Its rows follow.
    expect(screen.getByRole("status").textContent).toBe("Chain verified" + chainVerified(HEAD + n));
    expect(arrived()).toBe(step);
    expect(rows()[0]).toBe(String(HEAD + step));
    await tick(gap - 1);
    expect(arrived()).toBe(step);
    await tick(1);
    expect(arrived()).toBe(2 * step);
    // Every row is on screen before the next tail read is due.
    await tick(999 - gap);
    expect(arrived()).toBe(n);
    expect(reads("after=")).toBe(1);
    expect(document.querySelector("[data-seq=\"" + (HEAD + n) + "\"]")?.className).toContain("motion-safe:animate-in");
    expect(document.querySelector("[data-seq=\"" + HEAD + "\"]")?.className).not.toContain("animate-in");
  });

  it("exports every loaded record while the reveal is still under way", async () => {
    let blob: Blob | null = null;
    Object.defineProperty(URL, "createObjectURL", { configurable: true, value: (b: Blob) => { blob = b; return "#"; } });
    Object.defineProperty(URL, "revokeObjectURL", { configurable: true, value: () => {} });
    tailServes(batch(4));
    mount();
    await loaded(9);
    await tick(1000);
    await loaded(13);
    expect(arrived()).toBe(1);
    fireEvent.keyDown(screen.getByRole("button", { name: "Export loaded rows" }), { key: "Enter" });
    fireEvent.click(screen.getByRole("menuitem", { name: "CSV" }));
    expect(blob).not.toBeNull();
    const lines = (await (blob as unknown as Blob).text()).trim().split("\n");
    expect(lines.length).toBe(1 + 9 + 4);
    expect(lines[1].startsWith("4223,")).toBe(true);
  });

  it("shows the whole batch at once when the person asked for reduced motion", async () => {
    vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({ matches: query === "(prefers-reduced-motion: reduce)" }) as MediaQueryList);
    tailServes(batch(25));
    mount();
    await loaded(9);
    await tick(1000);
    await loaded(34);
    expect(arrived()).toBe(25);
    expect(document.querySelector("[data-seq=\"4244\"]")?.className).not.toContain("animate-in");
  });

  it("shows the broken alert at once when a batch fails re-hashing, with no row waiting on the reveal", async () => {
    const altered = batch(25).map((r) => (r.seq === 4230 ? { ...r, ce: r.ce.replace("File10", "File99") } : r));
    tailServes(altered);
    mount();
    await loaded(9);
    expect(screen.queryByRole("alert")).toBeNull();
    await tick(1000);
    // The clock stands still from here: the alert and the rows need no step of the reveal.
    await until(() => !!screen.queryByRole("alert"));
    expect(screen.getByRole("alert").textContent).toBe(chainBroken(4230));
    expect(screen.queryByText("Chain verified")).toBeNull();
    expect(arrived()).toBe(25);
    // A broken chain is read no further.
    await tick(3000);
    expect(reads("after=")).toBe(1);
  });

  it("lands each record once when a Reload answers while a tail read is out", async () => {
    let answer!: (fresh: AuditRow[]) => void;
    const fresh = batch(2);
    let reloaded = false;
    vi.mocked(listAudit).mockImplementation((q: string) => {
      const p = new URLSearchParams(q);
      if (p.get("after") === String(HEAD)) return new Promise((resolve) => { answer = resolve; });
      if (reloaded && p.get("order") === "desc") return Promise.resolve(WINDOW.concat(fresh).reverse());
      return Promise.resolve(serve(q));
    });
    mount();
    await loaded(9);
    await tick(1000);
    expect(reads("after=4219")).toBe(1);
    reloaded = true;
    vi.mocked(overview).mockResolvedValue({ audit: { head_seq: HEAD + 2 } });
    fireEvent.click(screen.getByRole("button", { name: "Reload the chain" }));
    await until(() => !!screen.queryByText(loadedWords(11, HEAD + 2)));
    answer(fresh);
    await tick(1000);
    await until(() => rows().includes("4221"));
    expect(rows().filter((seq) => seq === "4220" || seq === "4221")).toEqual(["4221", "4220"]);
    expect(screen.getByText(loadedWords(11, HEAD + 2))).toBeTruthy();
  });

  it("starts no second tail read while one is unanswered, so no record lands twice", async () => {
    let answer!: (fresh: AuditRow[]) => void;
    vi.mocked(listAudit).mockImplementation((q: string) => {
      if (new URLSearchParams(q).get("after") === String(HEAD)) return new Promise((resolve) => { answer = resolve; });
      return Promise.resolve(serve(q));
    });
    mount();
    await loaded(9);
    await tick(3000);
    expect(reads("after=")).toBe(1);
    answer(batch(2));
    await loaded(11);
    await tick(1000);
    expect(reads("after=4219")).toBe(1);
    expect(reads("after=4221")).toBe(1);
    expect(rows().filter((seq) => seq === "4220").length).toBe(1);
  });
});
