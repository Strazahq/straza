import { describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ChecksHead, DraftChecks } from "./draft-checks";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type DraftDetail, type DraftFinding } from "@/lib/api";
import { CONTACT, CONTACT_FAILED, GROUP, NOT_CHECKED_AGAIN, RISK_TAIL, nowAfter } from "@/lib/drafts-words";
import { absTime, agoWord } from "@/lib/words";
import { CODEX_CALLS, COVERAGE, COVERS_DETAIL, COVERS_RISK, CUT_RISK, DETAIL, DRAFT_22, GUARD_22, LOCAL_22, REACH_RISK, VERDICT, detailWith, oldServer } from "@/test/drafts-fixture";
import { APPLE_HOST, GOOGLE_TOKEN_HOST, PACKAGES, PLAY_HOST, TWO_SERVERS } from "@/test/publish-fixture";

// The checks of a draft: a heading row of counts, every class of line in
// the server's words with an empty class left out, how each block of the
// lines that widen access is confirmed said once under them, the passed
// lines and the notes opened on Show, and Contact it now on the line of a
// remote server nobody read.

const mount = (d = DETAIL, onContact = vi.fn(async () => undefined), omit?: string[], more = false) => {
  render(<TooltipProvider><DraftChecks detail={d} onContact={onContact} omit={omit} more={more} /></TooltipProvider>);
  return onContact;
};
const group = (cls: string) => document.querySelector('[data-group="' + cls + '"]') as HTMLElement | null;
const line = (code: string) => document.querySelector('[data-finding="' + code + '"]') as HTMLElement;
const acks = () => [...document.querySelectorAll("[data-confirm] [data-ack-words]")].map((s) => s.textContent);
const undo = () => document.querySelector("[data-confirm] [data-undo]")?.textContent;

describe("the checks", () => {
  it("draws each class under its heading with the server's sentence, fix and words", () => {
    mount(DETAIL, undefined, undefined, true);
    expect(within(group("risk") as HTMLElement).getByText(VERDICT.risks[1].sentence)).toBeTruthy();
    expect(group("risk")?.querySelector("h3")?.textContent).toBe(GROUP.risk + "· " + RISK_TAIL);
    expect(line("reach.new").querySelector("[data-ack-words]")).toBeNull();
    expect(acks()).toEqual([]);
    expect(undo()).toBe("Publishing the old version again does not undo it.");
    expect(group("warning")?.textContent).toContain("Assign them after publishing, or let the identity manager do it.");
    expect(group("warning")?.textContent).toContain(nowAfter("reached", "leaves the role"));
    expect(group("unchecked")?.textContent).toContain(VERDICT.unchecked[0].sentence);
    expect(group("passed")?.textContent).toContain(VERDICT.passed[0].sentence);
    expect(group("info")?.textContent).toContain(VERDICT.info[0].sentence);
  });

  it("keeps the lines before Publish open, and leaves the passed lines and the notes out until Show", () => {
    mount();
    for (const cls of ["risk", "warning", "unchecked"]) expect(group(cls)).not.toBeNull();
    for (const cls of ["passed", "info"]) expect(group(cls)).toBeNull();
  });

  it("leaves out every class with no line, refused included", () => {
    mount(detailWith({ verdict: { warnings: [], info: [] } }), undefined, undefined, true);
    for (const cls of ["refused", "warning", "info"]) expect(group(cls)).toBeNull();
    expect(group("passed")?.tagName).toBe("SECTION");
  });

  it("leaves out the lines the page already says, and a class they empty", () => {
    mount(DETAIL, undefined, ["k-i1"], true);
    expect(group("info")).toBeNull();
  });

  it("names the count to type for the typed lines of a group, and leaves out what the rows above say", () => {
    const typed = (key: string, object: string): DraftFinding => ({ code: "policy.guardrail-changed", class: "risk", ack: "typed", typed: object, group: "policy.guardrail-changed", object: "PolicySet/" + object, key, sentence: object + " stops asking for approval." });
    const tick = (key: string): DraftFinding => ({ code: "reach.new", class: "risk", ack: "tick", group: "reach.new", object: "Role/" + key, key, sentence: key + " reaches more." });
    mount(detailWith({ verdict: { risks: [typed("a", "set-a"), typed("b", "set-b"), tick("r1"), tick("r2")] } }));
    expect(acks()).toEqual(["Type 2 when you publish, the number of policies it loosens."]);
    expect(document.querySelectorAll("[data-ack-words]").length).toBe(1);
  });

  it("says a block of ticks undoes on publishing the old version, and a block this reader cannot confirm once", () => {
    mount(detailWith({ verdict: { risks: [REACH_RISK] } }));
    expect(undo()).toBe("Publishing the old version again undoes it.");
    document.body.innerHTML = "";
    mount(detailWith({ verdict: { risks: [CUT_RISK, { ...CUT_RISK, key: "k-cut-2" }] } }));
    expect(acks()).toEqual(["Only someone who may read what this line names can confirm it, so ask an admin who may read it to publish this draft."]);
  });

  // The covers widening is the case no gain row shows: a row from the
  // coverage list, with the objects now and after and who holds the role.
  it("shows a covers widening as a row of the objects now and after, and who holds the role", () => {
    mount(COVERS_DETAIL);
    expect(line("role.covers-wider")).toBeNull();
    const row = document.querySelector('[data-widens-covers="tracker-triage"]') as HTMLElement;
    const cells = [...row.children].map((c) => c.textContent);
    expect(cells).toEqual(["ObjectsTicketsontracker", "Fortracker-triage1 holder", "NowT-1", "", "After publishing+ T-2+ T-3T-1"]);
    expect([...row.querySelectorAll("[data-added]")].map((c) => c.getAttribute("data-name"))).toEqual(["T-2", "T-3"]);
    expect(acks()).toEqual([]);
  });

  it("counts the holders in the plural", () => {
    mount(detailWith({ ...COVERS_DETAIL, verdict: { ...COVERS_DETAIL.verdict, objects: [{ ...COVERAGE, holders_count: 3 }] } }));
    expect(document.querySelector('[data-widens-covers="tracker-triage"]')?.textContent).toContain("tracker-triage3 holders");
  });

  it("keeps the sentence and its Now and After for a server that sends no coverage list", () => {
    mount(detailWith({ ...COVERS_DETAIL, verdict: { ...COVERS_DETAIL.verdict, objects: undefined } }));
    expect(line("role.covers-wider").textContent).toBe(COVERS_RISK.sentence + nowAfter("T-1", "T-1, T-2, T-3"));
    expect(document.querySelector("[data-widens-covers]")).toBeNull();
  });

  // A server's own secret and a role's secret saved for the other
  // credential type are two warnings with one code, one object and so one
  // key.
  it("draws two warnings with one key as two rows", () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const other = (sentence: string): DraftFinding => ({ code: "ready.secret-other-kind", class: "warning", object: "App/invoices", key: "k-other", sentence });
    mount(detailWith({ verdict: { warnings: [other("The shared secret of invoices was saved for the other credential type."), other("The secret of billing on invoices was saved for the other credential type.")] } }));
    expect([...(group("warning") as HTMLElement).querySelectorAll('[data-finding="ready.secret-other-kind"]')].map((r) => r.querySelector("span")?.textContent)).toEqual([
      "The shared secret of invoices was saved for the other credential type.", "The secret of billing on invoices was saved for the other credential type.",
    ]);
    expect(errors.mock.calls.filter((c) => String(c[0]).includes("same key"))).toEqual([]);
    errors.mockRestore();
  });

  it("renders a line whose code it does not know by its class", () => {
    mount(detailWith({ verdict: { warnings: [{ code: "future.code", class: "warning", key: "k-f", sentence: "A line from a newer server." }] } }));
    expect(group("warning")?.textContent).toContain("A line from a newer server.");
  });

  it("offers Contact it now on a remote server nobody read, and hands the object to the page", async () => {
    const onContact = mount();
    const unchecked = group("unchecked") as HTMLElement;
    await userEvent.click(within(unchecked).getByRole("button", { name: CONTACT }));
    expect(onContact).toHaveBeenCalledWith("App/github");
  });

  it("shows why a contact did not finish in the server's own words", async () => {
    const sentence = "Straza contacted api.githubcopilot.com and it did not answer as an MCP server: it answered with HTTP 401. Check the address in the draft.";
    mount(DETAIL, vi.fn(async () => { throw new ApiError(sentence, 502); }));
    await userEvent.click(within(group("unchecked") as HTMLElement).getByRole("button", { name: CONTACT }));
    await waitFor(() => expect((screen.getByRole("alert")).textContent).toBe(CONTACT_FAILED + " " + sentence));
  });

  it("offers no Contact on a decided draft or a server that is not remote", () => {
    mount(detailWith({ draft: { state: "published" } }));
    expect(screen.queryByRole("button", { name: CONTACT })).toBeNull();
  });
});

// A folded line that names its rules: its sentence, then one tag per rule
// with that rule's calls as the hover, read from the set the draft writes.
describe("a line that lists files", () => {
  const files = (over: Partial<DraftFinding>): DraftFinding => ({
    code: "server.sends-files", class: "risk", ack: "tick", object: "App/pics", key: "k-files", sentence: "The tool put sends files from the agent's machine to api.example.com.",
    after: "put */* up to 100 MB", ...over,
  });
  it.each<[string, Partial<DraftFinding>, string[], boolean]>([
    ["shows them as the rows of the publish dialog in place of the words after publishing", { files: [{ tool: "put", types: ["*/*"], max_bytes: 100_000_000 }], note: "A note." }, ["put", "every type", "100 MB"], false],
    ["shows the words of a server that sends no list", {}, [], true],
  ])("%s", (_case, over, cells, words) => {
    mount({ ...DETAIL, verdict: { ...DETAIL.verdict, risks: [files(over)] } });
    const g = group("risk") as HTMLElement;
    expect([...g.querySelectorAll("[data-file-row] > :first-child, [data-file-type], [data-file-size]")].map((c) => c.textContent)).toEqual(cells);
    expect(!!line("server.sends-files")).toBe(words);
    expect(g.textContent?.includes("After publishing: put */* up to 100 MB.")).toBe(words);
    expect(g.textContent?.includes("A note.")).toBe(!!over.note);
  });
});

// The lines about one address, and the files, read as the rows the publish
// dialog confirms them in, and count as often as it asks.
describe("the rows of a new server", () => {
  const rows = () => [...document.querySelectorAll("[data-server-rows]")].map((s) => [s.getAttribute("data-server-rows"), [...s.querySelectorAll("h4")].map((h) => h.textContent), [...s.querySelectorAll("[data-address]")].map((a) => a.getAttribute("data-address")), !!s.querySelector("[data-object], [data-tag]")]);
  it.each(PACKAGES)("draws the addresses and files of %s once, with no line of its own for them", (name, store, d) => {
    mount(d);
    const hosts = store === "play" ? [PLAY_HOST, GOOGLE_TOKEN_HOST] : [APPLE_HOST];
    expect(rows()).toEqual([["App/" + name, [hosts.length === 1 ? "New address" : "New addresses", "Files it may send"], hosts, false]]);
    expect(group("risk")?.querySelectorAll("[data-finding]").length).toBe(0);
    expect(within(group("risk") as HTMLElement).queryByRole("textbox")).toBeNull();
    expect(document.querySelector("[data-confirm]")).toBeNull();
  });
  it("names each server where the lines are about several", () => {
    mount(TWO_SERVERS);
    expect(rows()).toEqual([["App/desk", ["New address"], ["api.example.com"], true], ["App/shelf", ["New address"], ["api.example.com"], true]]);
  });
});

// The two lines of a server that signs its own tokens. The console words
// no code of its own, so a new code shows with the server's sentence.
describe("the lines of a server that signs its own tokens", () => {
  it.each<[string, Partial<DraftFinding>, string]>([
    ["server.token-signed", { sentence: "Straza will sign its own tokens for asc with the stored private key and send them to api.appstoreconnect.apple.com, which it does not do today." }, ""],
    ["server.token-identity", { sentence: "Straza will sign the tokens of asc with another audience.", before: "audience appstoreconnect-v1", after: "audience other" }, nowAfter("audience appstoreconnect-v1", "audience other")],
  ])("shows %s with its sentence and both sides", (code, over, sides) => {
    const f = { code, class: "risk", ack: "tick", object: "App/asc", key: "k-" + code, ...over } as DraftFinding;
    mount({ ...DETAIL, verdict: { ...DETAIL.verdict, risks: [f] } });
    expect(line(code).textContent).toBe(over.sentence + sides);
  });
});

describe("a line of several tools", () => {
  it("gives each tool a line of its own, and leaves out the words of both sides", () => {
    const lines = ["The tool a of pics also takes image/gif.", "The tool b of pics takes files up to 4 MB, up from 2 MB."];
    const f: DraftFinding = { code: "server.files-wider", class: "risk", ack: "tick", object: "App/pics", key: "k-wider", sentence: lines.join(" "), before: "a image/png up to 5 MB", after: "a image/png, image/gif up to 5 MB", lines };
    mount({ ...DETAIL, verdict: { ...DETAIL.verdict, risks: [f] } });
    const l = line("server.files-wider");
    expect([...l.querySelectorAll("[data-line]")].map((s) => s.textContent)).toEqual(lines);
    expect(l.textContent).not.toContain("After publishing");
  });
});

describe("a line that names its rules", () => {
  const tags = (el: Element) => [...el.querySelectorAll("[data-rule-tag]")].map((t) => [t.textContent, t.getAttribute("title")]);

  it("follows its sentence with one tag per rule, each titled with its calls, in the server's order", () => {
    mount(DRAFT_22);
    const guard = line("agent.guardrail");
    expect(guard.querySelector("span")?.textContent).toBe(GUARD_22.sentence);
    expect(tags(guard)).toEqual(CODEX_CALLS);
    for (const t of guard.querySelectorAll("[data-rule-tag]")) expect(t.className).toContain("font-mono");
    expect(guard.querySelector("[data-ack-words]")?.textContent).toBe("Type juno-codex-builtins when you publish to accept it.");
  });

  it("gives no title to a rule the set's document does not hold", () => {
    mount(DRAFT_22);
    expect(tags(line("policy.local-allow"))).toEqual([CODEX_CALLS[0], CODEX_CALLS[1], ["codex-gone", null]]);
  });

  it("says no Now and no After publishing on a line that names its rules", () => {
    mount(DRAFT_22);
    expect(line("policy.local-allow").textContent).not.toContain("After publishing");
    expect(line("policy.local-allow").textContent).toBe(LOCAL_22.sentence + "codex-agent-discoverycodex-timecodex-gone");
  });

  it("draws a line with no rules as before: its sentence and its After, and no tag", () => {
    mount(oldServer(DRAFT_22));
    expect(line("policy.local-allow").textContent).toBe(LOCAL_22.sentence + nowAfter("", LOCAL_22.after as string));
    expect(document.querySelector("[data-rule-tag]")).toBeNull();
  });
});

describe("the row beside the Checks heading", () => {
  const head = (d: DraftDetail, more = false, onMore = vi.fn()) => {
    render(<TooltipProvider><div data-head><ChecksHead detail={d} omit={["k-i1"]} more={more} onMore={onMore} /></div></TooltipProvider>);
    return onMore;
  };
  const counts = () => [...document.querySelectorAll("[data-checks-count]")].map((c) => [c.getAttribute("data-checks-count"), c.getAttribute("data-tone"), c.textContent]);
  const text = () => (document.querySelector("[data-head]") as HTMLElement).textContent;

  it("counts each class of an open draft that holds a line, in the tones of its group, and when it was checked", async () => {
    const onMore = head(detailWith({ verdict: { info: [...VERDICT.info, { code: "info.no-change", class: "info", key: "k-i2", sentence: "Nothing changes." }] } }));
    expect(counts()).toEqual([["risk", "warn", "2 to confirm"], ["warning", "warn", "2 warnings"], ["unchecked", "unknown", "1 not checked"], ["info", "plain", "1 note"], ["passed", "ok", "1 passed"]]);
    const ago = screen.getByText(agoWord(VERDICT.checked_at));
    expect(ago.getAttribute("title")).toBe(absTime(VERDICT.checked_at));
    await userEvent.click(screen.getByRole("button", { name: "Show" }));
    expect(onMore).toHaveBeenCalled();
  });

  it("counts a refusal, and offers no Show where nothing is folded", () => {
    head(detailWith({ verdict: { refused: [{ code: "names.taken", class: "refused", key: "k-r", sentence: "Taken." }], risks: [], warnings: [], unchecked: [], passed: [], info: [] } }));
    expect(counts()).toEqual([["refused", "danger", "1 refused"]]);
    expect(screen.queryByRole("button", { name: "Show" })).toBeNull();
  });

  it("says Hide once the folded lines are open", () => {
    head(DETAIL, true);
    expect(screen.getByRole("button", { name: "Hide" }).getAttribute("aria-expanded")).toBe("true");
  });

  const stored = { refused: 0, risks: 2, warnings: 1, unchecked: 0, revision: 2, checked_at: "2026-09-24T10:44:00Z" };
  it.each(["published", "discarded", "expired"] as const)("counts the stored check of a draft now %s, says when it was stored, and that it is not run again", async (state) => {
    head(detailWith({ draft: { state }, checks: stored }));
    expect(counts()).toEqual([["risk", "warn", "2 widen access"], ["warning", "warn", "1 warning"]]);
    const words = { published: "before publishing", discarded: "before it was discarded", expired: "before it expired" }[state];
    for (const said of ["revision 2", absTime(stored.checked_at), words]) expect(text()).toContain(said);
    await userEvent.hover(screen.getByRole("button", { name: "Help: Checks" }));
    expect((await screen.findByRole("tooltip")).textContent).toContain(NOT_CHECKED_AGAIN[state]);
  });

  it("says nothing was to confirm when every stored count is zero", () => {
    head(detailWith({ draft: { state: "published" }, checks: { ...stored, risks: 0, warnings: 0 } }));
    expect(counts()).toEqual([]);
    expect(text()).toContain("nothing to confirm");
  });

  it("says no check is stored for a decided draft the server stored none of", () => {
    head(detailWith({ draft: { state: "expired" } }));
    expect(text()).toBe("no check stored");
    expect(screen.getByRole("button", { name: "Help: Checks" })).toBeTruthy();
  });
});
