import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DecideRefusal } from "./approval-decide";
import { ApprovalDialog, type BeforeSetup } from "./approval-dialog";
import { TooltipProvider } from "@/components/ui/tooltip";
import * as SW from "@/self-service/words";
import { ApiError, type ApprovalRow, getPolicy } from "@/lib/api";
import { notify } from "@/lib/notify";
import {
  APPROVE,
  APPROVE_REQUEST,
  CLOSE,
  DECIDE_BY_HELP_HOLD,
  DECIDE_BY_HELP_HOOK,
  DECIDE_BY_HELP_TICKET,
  DENY,
  DENY_REQUEST,
  DETAILS,
  ENDED,
  FACT_DECIDE_BY,
  FACT_WHO,
  IF_APPROVE,
  IF_DENY,
  KIND_SAYS,
  KIND_SAYS_HOOK,
  OPEN_RULE,
  OPEN_SESSION,
  OPEN_TRANSCRIPT,
  PARAMS_EMPTY,
  PARAMS_NONE,
  REASON_GOES,
  REASON_LABEL,
  SAYS_OWN,
  SHOW_JSON,
  UNVERIFIED,
  USE_BROWSER,
  type Verdict,
  alreadyDecided,
  approveDoes,
  approvedToast,
  decideHelp,
  decidedWhere,
  deniedToast,
  denyDoes,
  doesLine,
  expiredLine,
  notYours,
  openRole,
  requestTitle,
  signedWords,
  sponsoredWords,
  stateLine,
  whoLine,
} from "@/lib/approval-words";
import { refused } from "@/lib/say";
import { absTime } from "@/lib/words";

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  getPolicy: vi.fn(),
}));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));

const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();
const seat = { user: "alice", roles: ["straza-admin"] };
const YAML = [
  "apiVersion: straza.dev/v1beta1", "kind: PolicySet", "metadata:", "  name: dev-guardrails", "spec:", "  rules:",
  "    - id: dev-mcp-env-ticket", "      tools: [mcp.call]", "      effect: allow", "      mode: approve",
  "      approve:", "        class: ticket", "        grantTTLSeconds: 7200", "",
].join("\n");

const base: ApprovalRow = {
  id: "apr_hold", state: "pending", createdAt: "", expiresAt: "", decidedAt: null,
  user: "u-joe", username: "joe-java-developer-agent", session: "0199c1a2-7e3f-7000-8000-000000000001",
  rule: "dev-mcp-sum-approval-showcase", set: "dev-guardrails", lane: "gateway",
  summary: "mcp.call demo-tools:get-sum", justification: "Adding the two build durations the user asked about.",
  approverRoles: [], approverUsers: ["alice"], selfApproval: false, mode: "approve",
  decidedBy: "", decidedByName: "",
};

let hold: ApprovalRow;
let ticket: ApprovalRow;
let onHook: ApprovalRow;
let denied: ApprovalRow;
let gone: ApprovalRow;
let write: ApprovalRow;

// send is the queue's decide lane, get its single read after a 409, decided
// the record handed back, closed the dialog's own close and reread its read
// of the request once the time is up.
const send = vi.fn();
const getOne = vi.fn();
const decided = vi.fn();
const closed = vi.fn();
const reread = vi.fn();
type Lane = { get?: ((id: string) => Promise<ApprovalRow | null>) | null; needsDevice?: boolean; beforeSetup?: BeforeSetup };
const ui = (row: ApprovalRow, isMine = true, isStuck = false, holders: Record<string, number> = {}, lane: Lane = {}) => (
  <TooltipProvider>
    <ApprovalDialog
      row={row} open onOpenChange={closed} seat={seat} holders={holders} isMine={isMine} isStuck={isStuck}
      needsDevice={lane.needsDevice} decide={send} get={lane.get === undefined ? getOne : lane.get} onDecided={decided}
      reread={reread} beforeSetup={lane.beforeSetup}
    />
  </TooltipProvider>
);
const mount = (...args: Parameters<typeof ui>) => render(ui(...args));
// setUp is the page's setup, and SETUP the page's hook before any device of
// the reader is set up, in the self-service page's own words.
const setUp = vi.fn();
const SETUP: BeforeSetup = { onSetUp: setUp, line: SW.ANSWER_NEEDS_DEVICE, canSetUp: true };
const dialog = () => screen.getByRole("dialog");
const one = (selector: string) => document.querySelector(selector) as HTMLElement;
const fact = (label: string) => one('[data-fact="' + label + '"]');
const foot = () => within(one("[data-slot=dialog-footer]"));
const press = (verdict: Verdict) => userEvent.click(foot().getByRole("button", { name: verdict === "approve" ? APPROVE : DENY }));
// folded says that an element stands in a fold, which a person must open.
const folded = (el: Element) => el.closest("details") !== null;
// helpText is what the help icon says when a person points at it.
const helpText = async (icon: HTMLElement) => {
  await userEvent.hover(icon);
  return waitFor(() => {
    const id = icon.getAttribute("aria-describedby");
    expect(id).toBeTruthy();
    return document.getElementById(id as string)!.textContent;
  });
};

describe("the request dialog", () => {
  beforeEach(() => {
    send.mockReset();
    getOne.mockReset();
    decided.mockClear();
    closed.mockClear();
    reread.mockClear();
    setUp.mockClear();
    vi.mocked(notify.ok).mockClear();
    vi.mocked(getPolicy).mockResolvedValue({ name: "dev-guardrails", yaml: YAML } as never);
    hold = { ...base, createdAt: at(-28), expiresAt: at(92), argsPreview: '{\n  "a": 2,\n  "b": 40\n}', argvHashPrefix: "2f9c1a7e", bindingScope: "call" };
    ticket = { ...base, id: "apr_ticket", class: "ticket", rule: "dev-mcp-env-ticket", summary: "mcp.call demo-tools:get-env", createdAt: at(-60), expiresAt: at(86340), argsPreview: JSON.stringify({ user: "jdoe", options: { recompute: true }, notify: ["a@x", "b@x"] }, null, 2), argvHashPrefix: "c04d77a1", bindingScope: "call" };
    onHook = { ...base, id: "apr_held", createdAt: at(-75), expiresAt: at(45), lane: "hook", summary: "shell.exec: printf lf-q4-x", rule: "hold-printf", set: "lf-q4-hold", justification: "", argsPreview: "printf lf-q4-x", bindingScope: "call", approverUsers: undefined, approverRoles: ["sec-approvers"] };
    denied = { ...base, id: "apr_denied", state: "denied", createdAt: at(-3720), expiresAt: at(-3600), decidedAt: at(-120), decidedBy: "u-alice", decidedByName: "alice", channel: "console", decidedReason: "walk cleanup", argsPreview: "{}", argvHashPrefix: "7d1e5b90" };
    gone = { ...onHook, id: "apr_expired", state: "expired", createdAt: at(-7320), expiresAt: at(-7200) };
    write = { ...onHook, id: "apr_write", summary: "file.write: /w/b.txt", argsPreview: '/w/b.txt\n\n{\n  "content": "echo start",\n  "file_path": "/w/b.txt"\n}' };
  });

  it("opens in the middle with the focus on the close button of its head and no tooltip of its own", async () => {
    mount(hold);
    expect(dialog().getAttribute("data-request-dialog")).toBe("apr_hold");
    await waitFor(() => expect(document.activeElement).toBe(within(dialog()).getByRole("button", { name: CLOSE })));
    expect(document.activeElement!.closest("[data-slot=dialog-footer]")).toBe(null);
    expect(screen.queryByRole("tooltip")).toBe(null);
  });

  // A person who presses Enter on a window that just opened, or in the
  // reason field, has not answered.
  it.each<[string, () => Promise<void>, boolean]>([
    ["on the window as it opens, which closes it", async () => { await waitFor(() => expect(document.activeElement?.textContent).toBe(CLOSE)); }, true],
    ["in the reason field", async () => { await userEvent.type(screen.getByLabelText(REASON_LABEL), "looks fine"); }, false],
  ])("answers nothing on Enter %s", async (_what, arrange, closes) => {
    mount(hold);
    await arrange();
    await userEvent.keyboard("{Enter}");
    expect(send).not.toHaveBeenCalled();
    expect(closed.mock.calls).toEqual(closes ? [[false]] : []);
  });

  it("closes on Escape and on its close button", async () => {
    mount(hold);
    await userEvent.keyboard("{Escape}");
    await userEvent.click(within(dialog()).getByRole("button", { name: CLOSE }));
    expect(closed.mock.calls).toEqual([[false], [false]]);
  });

  it("fills a phone's screen, is 720 px wide above the sm breakpoint, and scrolls its body between the head and the foot", () => {
    mount(hold);
    const box = dialog();
    for (const cls of ["h-dvh", "max-w-none", "top-0", "left-0", "sm:h-auto", "sm:max-w-[min(720px,calc(100%-2rem))]", "sm:top-[50%]", "sm:left-[50%]"]) expect(box.className.split(" ")).toContain(cls);
    // The kit's margins of a narrow page would leave a gap around the window.
    expect(box.className).not.toContain(" max-w-[calc(100%-2rem)]");
    const body = one("[data-says]").parentElement!;
    // Rows of their content's height keep the table whole, which a phone would otherwise cut off with no way to scroll it.
    for (const cls of ["overflow-y-auto", "min-h-0", "flex-1", "grid", "auto-rows-max"]) expect(body.className.split(" ")).toContain(cls);
    expect(body.contains(one("[data-strip]"))).toBe(false);
    expect(body.contains(one("[data-slot=dialog-footer]"))).toBe(false);
    expect(body.parentElement).toBe(box);
  });

  it.each<[string, () => ApprovalRow, string, string]>([
    ["a tool call", () => hold, "demo-tools · get-sum", "demo-tools · get-sum for joe-java-developer-agent"],
    ["a decided tool call", () => denied, "demo-tools · get-sum", "demo-tools · get-sum for joe-java-developer-agent"],
    ["a command", () => onHook, "Run a command", "Run a command printf lf-q4-x for joe-java-developer-agent"],
    ["a file write, which it tells from a read", () => write, "file.write: /w/b.txt", "file.write: /w/b.txt for joe-java-developer-agent"],
    ["a file read", () => ({ ...write, summary: "file.read: /w/b.txt" }), "file.read: /w/b.txt", "file.read: /w/b.txt for joe-java-developer-agent"],
    ["a web fetch", () => ({ ...write, summary: "net.fetch: https://a.example/x" }), "net.fetch: https://a.example/x", "net.fetch: https://a.example/x for joe-java-developer-agent"],
    ["a tool Straza does not classify", () => ({ ...write, summary: "other: refund_order" }), "refund_order", "refund_order for joe-java-developer-agent"],
    ["a tool with a hidden character in its name", () => ({ ...hold, summary: "mcp.call demo-tools:get\u202Esum" }), "demo-tools · get\\u202Esum", "demo-tools · get\\u202Esum for joe-java-developer-agent"],
    ["a file with a hidden character in its path", () => ({ ...write, summary: "file.write: /w/b\u200B.txt" }), "file.write: /w/b\\u200B.txt", "file.write: /w/b\\u200B.txt for joe-java-developer-agent"],
  ])("titles the window of %s with what is asked, and adds who asks for a screen reader", (_what, pick, title, name) => {
    mount(pick(), false);
    const heading = within(dialog()).getByRole("heading");
    expect(heading.firstChild!.textContent).toBe(title);
    expect(heading.firstChild!.textContent).toBe(requestTitle(pick()));
    expect(screen.getByRole("dialog", { name })).toBe(dialog());
    expect((heading.querySelector("span") as HTMLElement).className).toContain("sr-only");
  });

  it.each([
    ["an agent", { requesterKind: "nhi" }, "agent", "bg-teal-bg", true],
    ["a person", { requesterKind: "human" }, "person", "bg-pill", true],
    ["a requester whose kind the record does not say", {}, null, "bg-pill", false],
  ])("names %s in a pill", (_what, patch, kind, fill, icon) => {
    mount({ ...hold, ...patch } as ApprovalRow);
    const pill = one("[data-strip] [data-requester]");
    expect(pill.textContent).toBe("joe-java-developer-agent");
    expect(pill.getAttribute("data-requester")).toBe(kind ?? "");
    expect(pill.className).toContain(fill);
    expect(!!pill.querySelector("svg")).toBe(icon);
  });

  it.each([
    ["a held call", () => hold, "Agent blocked", "warn", "text-warn", /^1 m 3\d s left$/, KIND_SAYS.hold, true],
    ["a call the hook held", () => onHook, "Agent blocked", "warn", "text-warn", /^4\d s left$/, KIND_SAYS_HOOK, true],
    ["a call the agent does not wait for", () => ticket, "Agent carries on", "plain", "text-foreground", /^23 h 5\d min left$/, KIND_SAYS.ticket, false],
  ])("says under the title what the agent does with %s and how long is left", (_what, pick, word, tone, clock, left, says, bar) => {
    mount(pick());
    const chip = one("[data-strip] [data-kind]");
    expect(chip.textContent).toBe(word);
    expect(chip.getAttribute("data-tone")).toBe(tone);
    expect(chip.getAttribute("title")).toBe(says);
    expect(one("[data-time-left]").textContent).toMatch(left);
    expect(one("[data-time-left]").className).toContain(clock);
    const drain = document.querySelector("[data-drain]") as HTMLElement | null;
    expect(!!drain).toBe(bar);
    if (drain) expect(drain.getAttribute("aria-hidden")).toBe("true");
  });

  it("drains the bar with the time left", () => {
    mount(hold);
    // The call was held 28 s ago and runs out in 92 s, so 92 of 120 seconds are left.
    expect((one("[data-drain]").firstElementChild as HTMLElement).style.width).toBe("77%");
  });

  // The two words of the policy language say nothing to a person who answers.
  it.each<[string, () => ApprovalRow, boolean]>([
    ["a held call", () => hold, true],
    ["a held command", () => onHook, true],
    ["a call the agent does not wait for", () => ({ ...ticket, rule: "env" }), true],
    ["a request of someone else", () => ({ ...ticket, rule: "env" }), false],
    ["a request whose time ran out", () => ({ ...gone, rule: "printf", set: "dev" }), false],
    ["a decided one", () => denied, false],
  ])("says neither hold nor ticket on the window of %s, in Details and behind each help icon too", async (_what, pick, isMine) => {
    mount({ ...pick(), rule: "r1", set: "s1" }, isMine);
    const helps = [...document.querySelectorAll("[data-help]")] as HTMLElement[];
    const texts = [dialog().textContent!, ...[...document.querySelectorAll("[title]")].map((el) => el.getAttribute("title")!)];
    for (const help of helps) {
      await userEvent.hover(help);
      await waitFor(() => expect(help.getAttribute("aria-describedby")).toBeTruthy());
      texts.push(document.getElementById(help.getAttribute("aria-describedby")!)!.textContent!);
    }
    expect(helps.length).toBeGreaterThan(0);
    for (const text of texts) expect(text).not.toMatch(/\b(hold|holds|ticket|tickets)\b/i);
  });

  it("quotes the agent's reason first, with an unverified chip, and says in one quiet line when it gave none", () => {
    const view = mount(hold);
    const says = one("[data-says]");
    expect(says.parentElement!.firstElementChild).toBe(says);
    const chip = one("[data-says] [data-unverified]");
    expect(chip.textContent).toBe(UNVERIFIED);
    expect(chip.getAttribute("data-tone")).toBe("plain");
    expect(chip.getAttribute("title")).toBe(SAYS_OWN);
    expect(one("[data-justification]").textContent).toBe("“Adding the two build durations the user asked about.”");
    view.unmount();
    for (const none of [onHook, { ...hold, justification: "" }]) {
      const quiet = mount(none, false);
      expect(one("[data-justification-none]").textContent).toBe("The agent gave no reason.");
      expect(document.querySelector("[data-says], [data-unverified]")).toBe(null);
      quiet.unmount();
    }
  });

  it("shows the parameters as a table with no fold and no heading row, each name the heading of its row", () => {
    mount(hold);
    const table = one("[data-params]");
    expect(folded(table)).toBe(false);
    expect(table.getAttribute("aria-label")).toBe("Parameters");
    expect(table.querySelector("thead")).toBe(null);
    expect([...table.querySelectorAll("tr")].map((tr) => tr.textContent)).toEqual(["a2", "b40"]);
    expect([...table.querySelectorAll("tbody th")].map((th) => [th.getAttribute("scope"), th.textContent])).toEqual([["row", "a"], ["row", "b"]]);
    // The first row can be a heading over both columns, so the columns take their width from the colgroup.
    expect(table.querySelectorAll("colgroup col").length).toBe(2);
    // It comes right after the reason, and Details after it.
    expect(one("[data-says]").nextElementSibling).toBe(table);
    expect(table.nextElementSibling).toBe(one("[data-details]"));
  });

  // The names and the values are the agent's. A heading, a count, a literal
  // and an empty object each have a look that no text of a cell can take.
  const NESTED = JSON.stringify({
    body: { operations: [{ create: { name: "one", on: false } }, { create: { name: "false", on: true } }], filter: {}, word: "empty" },
    "body › operations 2 of 2": { x: 1 }, tags: ["a@x", "", "b@x"], customerId: "1234567890",
  }, null, 2);
  const texts = (selector: string) => [...document.querySelectorAll(selector)].map((el) => el.textContent);
  it.each([["a held call", () => hold], ["a call the agent does not wait for", () => ticket]])("draws the nested parameters of %s under headings with their whole path, and no JSON", (_what, pick) => {
    mount({ ...pick(), argsPreview: NESTED });
    expect(texts("[data-param-group]")).toEqual(["body", "body › operations 1 of 2 › create", "body › operations 2 of 2 › create", '"body › operations 2 of 2"']);
    expect(texts("[data-params] tbody tr")).toEqual([
      "tagsa@xb@x", "customerId1234567890",
      "body", "filterempty", "wordempty",
      "body › operations 1 of 2 › create", "nameone", "onfalse",
      "body › operations 2 of 2 › create", "namefalse", "ontrue",
      '"body › operations 2 of 2"', "x1",
    ]);
    expect(document.querySelector("[data-stored], [data-params-none]")).toBe(null);
  });

  it("sets a count apart from a name, a literal and an empty object apart from a text, and each name apart from the text around it", () => {
    mount({ ...hold, argsPreview: NESTED });
    const heads = [...document.querySelectorAll("[data-param-group]")];
    expect(heads.map((h) => [...h.querySelectorAll("[data-place]")].map((p) => p.textContent))).toEqual([[], ["1 of 2"], ["2 of 2"], []]);
    const place = heads[1].querySelector("[data-place]")!;
    for (const cls of ["font-sans", "text-foreground"]) expect(place.className).toContain(cls);
    for (const cls of ["font-mono", "text-muted-foreground"]) expect(heads[1].className).toContain(cls);
    // A name in a right-to-left script turns only itself, so it stands in an element of its own direction.
    expect([...heads[1].querySelectorAll("bdi")].map((b) => b.textContent)).toEqual(["body", "operations", "create"]);
    expect(texts("[data-literal]")).toEqual(["false", "true", "1"]);
    expect(one("[data-literal]").className).toContain("font-mono");
    expect(texts("[data-empty]")).toEqual(["empty"]);
    expect(one("[data-empty]").className).toContain("italic");
    expect(one("[data-param=word] td:last-child").querySelector("[data-empty]")).toBe(null);
  });

  it("puts each value of a list on a line of its own, with lines between them only where a value draws nothing or wraps", () => {
    const view = mount({ ...hold, argsPreview: NESTED });
    const entries = [...one("[data-param=tags] td:last-child").children];
    expect(entries.map((e) => e.textContent)).toEqual(["a@x", "", "b@x"]);
    expect(entries.map((e) => e.className.includes("border-t"))).toEqual([false, true, true]);
    view.unmount();
    mount(ticket);
    expect([...one("[data-param=notify] td:last-child").children].map((e) => e.className.includes("border-t"))).toEqual([false, false]);
  });

  it("draws a long list of objects with one value each as one numbered list, under its path and its count", () => {
    const videos = Array.from({ length: 18 }, (_, i) => ({ asset: "customers/1/assets/" + (100 + i) }));
    mount({ ...ticket, argsPreview: JSON.stringify({ body: { videos }, id: 7 }, null, 2) });
    expect(texts("[data-param-group]")).toEqual(["body › videos 18 entries"]);
    const count = one("[data-param-group] [data-place]");
    expect(count.textContent).toBe("18 entries");
    // The agent can name a list "18 entries", so the count has the look of a place, which no name can take.
    for (const cls of ["font-sans", "text-foreground"]) expect(count.className).toContain(cls);
    const list = one("[data-param=asset] ol");
    expect(list.className).toContain("list-decimal");
    expect([...list.children].map((li) => li.textContent)).toEqual(videos.map((v) => v.asset));
    expect(document.querySelectorAll("[data-param=asset]").length).toBe(1);
    expect(folded(list)).toBe(false);
  });

  it("keeps the look of an escape and of a number inside a numbered list", () => {
    mount({ ...hold, argsPreview: '{\n  "to": [\n    {\n      "id": "a\\u200Bb"\n    },\n    {\n      "id": 5\n    }\n  ]\n}' });
    expect(texts("[data-param=id] li")).toEqual(["a\\u200Bb", "5"]);
    expect(texts("[data-param=id] li [data-hidden]")).toEqual(["\\u200B"]);
    expect(texts("[data-param=id] li [data-literal]")).toEqual(["5"]);
  });

  // Without its line break this command reads as one comment, and without
  // its second space the second name reads as the first.
  it("draws the line breaks of a text and the spaces of a name as sent", () => {
    mount({ ...hold, argsPreview: JSON.stringify({ script: "echo ok #\nrm -rf /srv", "a b": 1, "a  b": 2 }, null, 2) });
    const cell = one("[data-param=script] td:last-child");
    expect(cell.textContent).toBe("echo ok #\nrm -rf /srv");
    expect(cell.className).toContain("whitespace-pre-wrap");
    const name = one("[data-param='a  b'] bdi");
    expect(name.textContent).toBe('"a  b"');
    expect(name.className).toContain("whitespace-pre-wrap");
  });

  // A joined emoji holds a character that draws nothing. The value keeps its
  // row, and the escape has a look that the same six characters typed by the
  // agent cannot take.
  it("writes a hidden character of a value as an escape in a look of its own", () => {
    mount({ ...hold, argsPreview: '{\n  "ad": "\u{1F469}\\u200D\u{1F4BB} at work",\n  "typed": "a\\\\u200Db",\n  "list": [\n    "x",\n    "\\u202E"\n  ]\n}' });
    expect(texts("[data-params] tbody tr")).toEqual(["ad\u{1F469}\\u200D\u{1F4BB} at work", "typeda\\u200Db", "listx\\u202E"]);
    expect(texts("[data-param=ad] [data-hidden]")).toEqual(["\\u200D"]);
    expect(texts("[data-param=typed] [data-hidden]")).toEqual([]);
    expect(texts("[data-param=list] [data-hidden]")).toEqual(["\\u202E"]);
    for (const cls of ["bg-warn-bg", "text-warn", "font-mono"]) expect(one("[data-hidden]").className).toContain(cls);
    expect(dialog().textContent).not.toMatch(/[\u200D\u202E]/);
  });

  // What the table cannot show whole stands as the stored text, with every
  // character that draws nothing written as its escape.
  it.each([
    ["a name given twice", '{\n  "a": 1,\n  "a": 2\n}', undefined],
    ["a hidden character in a name, which the server wrote as an escape", '{\n  "fi\\u202Ele": "x"\n}', undefined],
    ["a hidden character in a name, stored raw", '{\n  "fi\u202Ele": "x"\n}', '{\n  "fi\\u202Ele": "x"\n}'],
    ["JSON that is not in the server's layout", '{"a":{"b":1}}', undefined],
    ["a character with no picture in one of two names", '{\n  "amount": 1,\n  "amount\uFFFC": 1000000\n}', '{\n  "amount": 1,\n  "amount\\uFFFC": 1000000\n}'],
    ["runs of spaces and line breaks", '{\n  "a": 1,\n  "a": "x        y"\n}', undefined],
    ["a stored value that is no object", "[1,2]", undefined],
  ])("shows the stored text and no table for %s, with its spaces and line breaks as stored and no fold to open", (_what, preview, shown) => {
    mount({ ...hold, argsPreview: preview });
    expect(document.querySelector("[data-params]")).toBe(null);
    const box = one("[data-stored]");
    expect(box.textContent).toBe(shown || preview);
    expect(box.className).toContain("whitespace-pre-wrap");
    expect(folded(box)).toBe(false);
  });

  // A record stored before the server escaped every hidden character holds
  // them raw, and each part of the dialog shows the same escapes.
  it.each<[string, Partial<ApprovalRow>, string]>([
    ["a run of selectors behind an emoji in a call drawn as a table", { argsPreview: '{\n  "a": "\u{1F600}\uFE0F\uFE03\uFE04 ok"\n}' }, '{\n  "a": "\u{1F600}\uFE0F\\uFE03\\uFE04 ok"\n}'],
    ["an object replacement character in a call shown as text", { argsPreview: '{\n  "a\uFFFC": 1\n}' }, '{\n  "a\\uFFFC": 1\n}'],
    ["a zero-width space in a command", { lane: "hook", summary: "shell.exec: echo a\u200Bb", argsPreview: "echo a\u200Bb" }, "echo a\\u200Bb"],
  ])("shows %s with its escapes in the JSON block as in the rest of the dialog", (_what, patch, shown) => {
    mount({ ...hold, ...patch }, false);
    expect(one("[data-args]").textContent).toBe(shown);
    expect(dialog().textContent).not.toMatch(/[\uFFFC\u200B\uFE03]/);
  });

  // The server stores {} for a call without arguments, and nothing when it keeps no preview.
  it.each([
    ["a call with no arguments", () => ({ ...hold, argsPreview: "{}" }), PARAMS_EMPTY],
    ["a call whose arguments Straza did not keep", () => ({ ...hold, argsPreview: undefined }), PARAMS_NONE],
    ["a command whose text Straza did not keep", () => ({ ...onHook, argsPreview: undefined }), PARAMS_NONE],
  ])("says so in the open for %s", (_what, pick, sentence) => {
    mount(pick());
    expect(one("[data-params-none]").textContent).toBe(sentence);
    expect(folded(one("[data-params-none]"))).toBe(false);
    expect(document.querySelector("[data-params], [data-stored]")).toBe(null);
  });

  // A command's summary joins its lines and is cut at 160 characters, so the
  // box shows the command from the preview, every line of it. LONG is a
  // command of one line past 160 characters, and its summary the server's
  // cut of it, which drops the tail. A record stored before the server
  // escaped every hidden character can hold one raw, and the box escapes it
  // as the parameters are.
  const TAIL = "&& sh /tmp/run-the-tail.sh --really";
  const LONG = "curl -sS 'https://build.example.com/api/v2/artifacts?project=billing&branch=main' " + "--header 'Accept: application/json' ".repeat(3) + TAIL;
  it.each<[string, () => ApprovalRow, string]>([
    ["a command of three lines", () => ({ ...onHook, summary: "shell.exec: echo cleanup: ↵ rm -rf ~/src ↵ echo done", argsPreview: "echo cleanup:\nrm -rf ~/src\necho done" }), "echo cleanup:\nrm -rf ~/src\necho done"],
    ["a command longer than 160 characters, with its tail", () => ({ ...onHook, summary: "shell.exec: " + LONG.slice(0, 130) + "… (+" + (LONG.length - 130) + " characters)", argsPreview: LONG }), LONG],
    ["a command cut in the middle", () => ({ ...onHook, argsPreview: "echo start\n...[3000 bytes elided]...\necho end", argsTruncated: true, argsBytes: 5048 }), "echo start\n...[3000 bytes elided]...\necho end"],
    ["a decided command", () => ({ ...gone, summary: "shell.exec: cd /w ↵ make", argsPreview: "cd /w\nmake" }), "cd /w\nmake"],
    ["a command an approval_request asked for through the gateway", () => ({ ...ticket, lane: "gateway", summary: "shell.exec: make ↵ make release", argsPreview: "make\nmake release" }), "make\nmake release"],
    ["a command that reads as parameters", () => ({ ...onHook, argsPreview: '{\n  "a": 2\n}' }), '{\n  "a": 2\n}'],
    ["a stored command with a raw line separator", () => ({ ...onHook, summary: "shell.exec: echo a\u2028rm -rf ~/src", argsPreview: "echo a\u2028rm -rf ~/src" }), "echo a\\u2028rm -rf ~/src"],
    ["a command with no preview and a raw line separator in its summary", () => ({ ...onHook, summary: "shell.exec: echo a\u2028rm -rf ~/src", argsPreview: undefined }), "echo a\\u2028rm -rf ~/src"],
    ["a stored command with a raw tag character", () => ({ ...onHook, argsPreview: "echo a\u{E0001}" }), "echo a\\uDB40\\uDC01"],
    ["a command with no preview, as its summary", () => ({ ...onHook, summary: "shell.exec: cd /w ↵ make", argsPreview: undefined }), "cd /w ↵ make"],
  ])("shows %s in a box of its own, outside any fold", (_what, pick, shown) => {
    mount(pick(), false);
    const box = one("[data-command]");
    expect(box.textContent).toBe(shown);
    for (const cls of ["font-mono", "whitespace-pre-wrap", "wrap-anywhere"]) expect(box.className).toContain(cls);
    expect(folded(box)).toBe(false);
    expect(box.closest(".sr-only")).toBe(null);
    expect(document.querySelector("[data-params], [data-stored]")).toBe(null);
  });

  // An integer past 2^53 reads as the number the agent sent, in a list of
  // objects too, and the JSON block keeps the stored text.
  it("shows an integer past 2^53 with its digits, as a number, in the table and the JSON block", () => {
    const preview = '{\n  "channel_id": 1234567890123456789,\n  "to": [\n    {\n      "id": 1234567890123456800\n    },\n    {\n      "id": 1234567890123456801\n    }\n  ]\n}';
    mount({ ...hold, argsPreview: preview });
    expect(texts("[data-literal]")).toEqual(["1234567890123456789", "1234567890123456800", "1234567890123456801"]);
    expect(one("[data-args]").textContent).toBe(preview);
  });

  it("folds the record under one Details, closed, and leaves it as the person set it", async () => {
    const view = mount(hold);
    const details = one("[data-details]") as HTMLDetailsElement;
    expect(document.querySelectorAll("details").length).toBe(1);
    expect(details.open).toBe(false);
    expect(details.querySelector("summary")!.textContent).toBe(DETAILS);
    await userEvent.click(within(details).getByText(DETAILS));
    expect(details.open).toBe(true);
    // The dialog draws again with each tick of its clock.
    view.rerender(ui(hold));
    expect(details.open).toBe(true);
  });

  const labels = () => [...document.querySelectorAll("[data-details] [data-fact]")].map((el) => el.getAttribute("data-fact"));
  it("holds in Details what the window says nowhere else", async () => {
    mount(hold);
    expect(labels()).toEqual(["Who can decide", "If you approve", "If you deny", "Asked", "How it came in", "Decide by", "Policy rule", "Session", "Requested by", "JSON and hash"]);
    expect(one("[data-who]").textContent).toBe("You, as joe-java-developer-agent's sponsor. Nobody else.");
    expect(fact("If you approve").textContent).toContain(approveDoes(hold, null));
    expect(fact("If you deny").textContent).toContain("The call does not run. The agent is told who said no.");
    expect(fact("Asked").textContent).toMatch(/^Asked28 s ago · \d{4}-/);
    expect(one("[data-decide-by]").textContent).toMatch(/left · until .* · then the call is denied$/);
    expect(fact("Policy rule").textContent).toContain("dev-mcp-sum-approval-showcase in policy dev-guardrails");
    for (const door of [OPEN_SESSION, OPEN_TRANSCRIPT]) expect(within(fact("Session")).getByRole("button", { name: door })).toBeTruthy();
    expect(fact("Requested by").textContent).toContain("joe-java-developer-agent · " + sponsoredWords("alice"));
    expect(one("[data-args]").textContent).toBe(hold.argsPreview);
    expect(one("[data-hash]").textContent).toBe("sha256 2f9c1a7e…");
  });

  it("leaves the JSON and the hash out where Straza kept no parameters", () => {
    mount({ ...hold, argsPreview: undefined });
    expect(labels()).not.toContain("JSON and hash");
    expect(document.querySelector("[data-args], [data-hash]")).toBe(null);
  });

  it.each([
    ["an MCP call through the gateway", () => hold, "How it came inthrough the MCP gateway"],
    ["an MCP call the hook held", () => ({ ...hold, lane: "hook" }), "How it came infrom the hook on the agent's machine"],
    ["a command the hook held", () => onHook, "How it came infrom the hook on the agent's machine"],
    ["a command an approval_request asked for through the gateway", () => ({ ...ticket, lane: "gateway", summary: "shell.exec: make release" }), "How it came inthrough the MCP gateway · Runs on the agent's machine."],
    ["a way in it does not know, never as the raw value", () => ({ ...hold, lane: "carrier-pigeon" }), "How it came inanother way in"],
  ])("says how %s came in, and where it runs if that is another place", (_what, pick, words) => {
    mount(pick(), false);
    expect(fact("How it came in").textContent).toBe(words);
  });

  it("says in Details what a yes and a no do, and reads the grant window from the rule", async () => {
    mount(ticket);
    await waitFor(() => expect(one("[data-if=approve] p").textContent).toBe("The agent's next try of this exact call runs once within 2 hours."));
    expect(one("[data-if=deny] p").textContent).toBe("Nothing runs. The agent is told who said no.");
    expect(getPolicy).toHaveBeenCalledWith("dev-guardrails");
  });

  it("leaves the window out when the policy cannot be read", async () => {
    vi.mocked(getPolicy).mockRejectedValue(new Error("no"));
    mount(ticket);
    await waitFor(() => expect(getPolicy).toHaveBeenCalled());
    expect(one("[data-if=approve] p").textContent).toBe("The agent's next try of this exact call runs once.");
  });

  it.each<[string, () => ApprovalRow, boolean, Record<string, number>, string]>([
    ["the reader as the sponsor", () => hold, true, {}, "You, as joe-java-developer-agent's sponsor. Nobody else."],
    ["another sponsor", () => hold, false, {}, "alice, as joe-java-developer-agent's sponsor. Not you."],
    ["the reader as a holder of the role", () => onHook, true, { "sec-approvers": 3 }, "You, as one of 3 people holding sec-approvers. The first to answer decides."],
  ])("says who can decide with the reason: %s", (_what, pick, isMine, holders, sentence) => {
    mount(pick(), isMine, false, holders);
    expect(one("[data-who]").textContent).toBe(sentence);
    expect(one("[data-who]").closest("[data-fact]")!.getAttribute("data-fact")).toBe(FACT_WHO);
  });

  // A window the reader cannot answer from says why in its foot, in the open.
  it("says in the foot who decides someone else's request, with Close", () => {
    mount(hold, false);
    expect(one("[data-not-yours]").textContent).toBe("alice, as joe-java-developer-agent's sponsor. Not you.");
    expect(one("[data-slot=dialog-footer]").contains(one("[data-not-yours]"))).toBe(true);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", CLOSE]);
  });

  it("warns in the foot that nobody can decide a stuck request, and points at the role and the rule", () => {
    mount(onHook, false, true);
    expect(one("[data-not-yours]").textContent).toContain(whoLine(onHook, seat, {}, false, true));
    expect(folded(one("[data-not-yours]"))).toBe(false);
    expect(within(one("[data-not-yours]")).getByRole("button", { name: openRole("sec-approvers") })).toBeTruthy();
    expect(within(one("[data-not-yours]")).getByRole("button", { name: OPEN_RULE })).toBeTruthy();
  });

  it("keeps the state word of a decided request, says who decided in the foot and leads Details with the decision", () => {
    mount(denied, false);
    const chip = one("[data-strip] [data-phase]");
    expect([chip.textContent, chip.getAttribute("data-tone")]).toEqual(["denied", "danger"]);
    expect(document.querySelector("[data-kind], [data-time-left], [data-drain], [data-covers], [data-ended]")).toBe(null);
    expect(one("[data-decided-line]").textContent).toMatch(/^Denied by alice from the console, 2 m ago\. Their reason: “walk cleanup”\.$/);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
    expect((one("[data-details]") as HTMLDetailsElement).open).toBe(false);
    expect(labels()).toEqual(["Decided by", "Their reason", "Signed with", "Who can decide", "Asked", "How it came in", "Policy rule", "Session", "Requested by", "JSON and hash"]);
    expect(fact("Decided by").textContent).toContain(decidedWhere(denied));
    expect(fact("Their reason").textContent).toContain("“walk cleanup”");
    expect(fact("Signed with").textContent).toContain(signedWords(denied));
  });

  it("says a stamp older than a day once in Asked and in Decided by, as days beside the date", () => {
    const old = { ...denied, createdAt: at(-3 * 86400 - 600), expiresAt: at(-3 * 86400), decidedAt: at(-2 * 86400 - 60) };
    mount(old, false);
    const stamp = /\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}/g;
    expect(fact("Asked").textContent).toMatch(/^Asked3 d ago · \d{4}-/);
    expect((fact("Asked").textContent || "").match(stamp)).toHaveLength(1);
    expect(fact("Decided by").textContent).toMatch(/ · 2 d ago$/);
    expect((fact("Decided by").textContent || "").match(stamp)).toHaveLength(1);
  });

  const ENDED_LINE = "The call was denied. The agent can ask again.";
  it.each<[string, () => ApprovalRow, boolean, string, string, string]>([
    ["whose time ran out", () => gone, true, "Time ran out", "danger", "Nobody decided within 2 minutes. The call was denied. The request was routed to sec-approvers, which nobody holds."],
    ["that closed before its time, since time did not run out", () => ({ ...gone, decidedAt: at(-7300) }), false, "expired", "plain", "The rule or its deciders changed before anybody decided. The call was denied."],
  ])("ends a request %s with what came of it and Close", (_what, pick, isStuck, word, tone, why) => {
    const r = pick();
    mount(r, true, isStuck);
    const chip = one("[data-strip] [data-phase]");
    expect([chip.textContent, chip.getAttribute("data-tone")]).toEqual([word, tone]);
    expect(one("[data-ended]").textContent).toBe(ENDED_LINE);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
    expect(document.querySelector("[data-covers], [data-time-left], [data-drain]")).toBe(null);
    expect(fact("Decided by").textContent).toBe("Decided by" + why);
    expect(why).toBe(expiredLine(r, isStuck));
  });

  it("words an ended request the same on the list", () => {
    expect(stateLine({ ...gone, decidedAt: at(-7300) }, "expired")).toBe("the rule or its deciders changed before anybody decided");
    expect(stateLine(gone, "expired")).toBe("nobody decided within 2 minutes");
  });

  // Only the server says that a request ended. A browser's clock that runs
  // ahead would otherwise take the buttons from a person who has time left.
  const late = (r: ApprovalRow): ApprovalRow => ({ ...r, createdAt: at(-125), expiresAt: at(-5) });
  it.each([["a held call", () => hold], ["a call the agent does not wait for", () => ticket]])("shows no time left on %s at zero by the browser's clock, and keeps both buttons", (_what, pick) => {
    mount(late(pick()));
    expect(one("[data-time-left]").textContent).toBe("0 s left");
    const bar = document.querySelector("[data-drain]");
    if (pick() === hold) expect((bar!.firstElementChild as HTMLElement).style.width).toBe("0%");
    else expect(bar).toBe(null);
    expect(one("[data-strip] [data-kind]")).not.toBe(null);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", DENY, APPROVE]);
    expect(document.querySelector("[data-ended], [data-phase]")).toBe(null);
    expect(dialog().textContent).not.toMatch(/Time ran out|The call was denied/);
    expect(document.getElementById(dialog().getAttribute("aria-describedby")!)?.textContent).toBe(doesLine(late(pick()), null));
  });

  it("lets a person approve whose clock runs two minutes ahead", async () => {
    // The server gave the call 120 s a moment ago, which this browser reads as long past.
    const r = { ...hold, createdAt: at(-121), expiresAt: at(-1) };
    send.mockResolvedValue({ ...r, state: "approved" });
    mount(r);
    await press("approve");
    await waitFor(() => expect(closed).toHaveBeenCalledWith(false));
    expect(send.mock.calls).toEqual([[r, "approve", ""]]);
  });

  it("ends a request when its record says so, though the browser's clock is behind and counts on", () => {
    const view = mount(hold);
    expect(one("[data-time-left]").textContent).toMatch(/^1 m 3\d s left$/);
    view.rerender(ui({ ...hold, state: "expired", decidedAt: at(100) }));
    expect(one("[data-strip] [data-phase]").textContent).toBe("Time ran out");
    expect(one("[data-ended]").textContent).toBe(ENDED_LINE);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
  });

  it("ends a request on the one press that the server refuses at zero, and asks for its record", async () => {
    send.mockRejectedValue(new ApiError("the request has expired", 410));
    mount(late(hold));
    await waitFor(() => expect(reread).toHaveBeenCalledTimes(1));
    await press("approve");
    const line = await waitFor(() => one("[data-final]"));
    expect(line.textContent).toBe(ENDED_LINE);
    const chip = one("[data-strip] [data-tone]");
    expect([chip.textContent, chip.getAttribute("data-tone")]).toEqual(["Time ran out", "danger"]);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
    expect(document.querySelector("[data-covers], [data-reason-field], [data-time-left], [data-drain], [data-kind]")).toBe(null);
    expect(fact("Decided by").textContent).toBe("Decided byNobody decided within 2 minutes. The call was denied.");
    expect(document.getElementById(dialog().getAttribute("aria-describedby")!)?.textContent).toBe(expiredLine(hold, false));
    expect(send).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(reread).toHaveBeenCalledTimes(2));
  });

  // The stamp of the end has whole seconds, so the end itself can be almost
  // a second later than the stamp.
  it.each<[string, number, number]>([
    ["a second after the stamp of its end", 3, 4000],
    ["at once when it opens past its end", -5, 0],
  ])("reads the request once more %s, and only once", async (_what, end, reads) => {
    vi.useFakeTimers({ shouldAdvanceTime: false });
    try {
      mount({ ...hold, expiresAt: at(end) });
      if (reads) {
        await act(async () => { await vi.advanceTimersByTimeAsync(reads - 50); });
        expect(reread).not.toHaveBeenCalled();
      }
      await act(async () => { await vi.advanceTimersByTimeAsync(100); });
      expect(reread).toHaveBeenCalledTimes(1);
      await act(async () => { await vi.advanceTimersByTimeAsync(60000); });
      expect(reread).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("reads a request that ended or was decided no more", async () => {
    for (const r of [gone, denied]) mount(r).unmount();
    await new Promise((r) => setTimeout(r, 50));
    expect(reread).not.toHaveBeenCalled();
  });

  // An answer that Straza did not confirm may have landed, so the refusal
  // stays with the buttons until the record says what came of the request.
  it("keeps an unconfirmed answer at zero, and drops it once the record says that the request ended", async () => {
    send.mockRejectedValue(new ApiError("unreachable", 0, true));
    const view = mount(hold);
    await press("approve");
    await screen.findByRole("alert");
    view.rerender(ui(late(hold)));
    expect(screen.getByRole("alert")).toBeTruthy();
    expect(foot().getByRole("button", { name: APPROVE })).toBeTruthy();
    view.rerender(ui({ ...late(hold), state: "expired", decidedAt: at(0) }));
    expect(screen.queryByRole("alert")).toBe(null);
    expect(one("[data-ended]").textContent).toBe(ENDED_LINE);
  });

  it("ends the window with the reason in one line, a red outline Deny and a primary Approve", () => {
    mount(hold);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", DENY, APPROVE]);
    const deny = foot().getByRole("button", { name: DENY });
    expect(deny.getAttribute("data-variant")).toBe("outline");
    expect(deny.className).toContain("border-danger");
    expect(foot().getByRole("button", { name: APPROVE }).getAttribute("data-variant")).toBe("default");
    const field = screen.getByLabelText(REASON_LABEL) as HTMLInputElement;
    expect(field.tagName).toBe("INPUT");
    expect(field.placeholder).toBe("Reason, optional");
    expect(field.title).toBe(REASON_GOES);
    expect(field.maxLength).toBe(500);
    expect(folded(field)).toBe(false);
  });

  it.each([
    ["someone else's request", () => mount(hold, false)],
    ["a stuck request", () => mount(onHook, false, true)],
    ["the reader's own request on a lane that cannot sign it", () => mount(hold, true, false, {}, { needsDevice: true })],
    ["a browser that is not set up", () => mount(hold, true, false, {}, { beforeSetup: SETUP })],
    ["a decided request", () => mount(denied, true)],
    ["a request whose time ran out", () => mount(gone, true)],
  ])("shows no reason field and no Deny or Approve on %s", (_what, arrange) => {
    arrange();
    expect(screen.queryByLabelText(REASON_LABEL)).toBe(null);
    for (const name of [DENY, APPROVE]) expect(within(dialog()).queryByRole("button", { name })).toBe(null);
  });

  it("says where the reader's own request is confirmed on a lane that cannot sign it", () => {
    mount({ ...hold, mode: "confirm" }, true, false, {}, { needsDevice: true });
    expect(one("[data-own-request]").textContent).toBe("This is your own request. Confirm it on your phone, or on the self-service page in a browser you set up. Open the self-service page");
    expect(within(one("[data-own-request]")).getByRole("link").getAttribute("href")).toBe("/self-service/approvals");
    expect(one("[data-who]").textContent).toBe("You, as the requester. Only you can confirm it, on a device that signs.");
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", CLOSE]);
  });

  // The page hands over the name of a device when it knows one, and no
  // button where the account may not set up a browser.
  const noButton = { ...SETUP, canSetUp: false };
  it.each<[string, BeforeSetup, string, string]>([
    ["names the device that can answer", { ...SETUP, device: "Dana's iPhone" }, "Answer on Dana's iPhone", USE_BROWSER],
    ["keeps the page's sentence when it knows no device", SETUP, SW.ANSWER_NEEDS_DEVICE, USE_BROWSER],
    ["names the device alone where the account may set up no browser", { ...noButton, device: "Dana's iPhone" }, "Answer on Dana's iPhone", CLOSE],
    ["keeps the page's sentence alone where the account may set up no browser", noButton, SW.ANSWER_NEEDS_DEVICE, CLOSE],
  ])("%s in a browser that is not set up", (_what, beforeSetup, line, button) => {
    mount(hold, true, false, {}, { beforeSetup });
    expect(one("[data-needs-device]").textContent).toBe(line);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual(["", button]);
    expect(one("[data-who]").textContent).toBe("You, as joe-java-developer-agent's sponsor. Nobody else.");
  });

  it("closes and opens the setup from Use this browser", async () => {
    mount(hold, true, false, {}, { beforeSetup: SETUP });
    await userEvent.click(foot().getByRole("button", { name: "Use this browser" }));
    expect(closed).toHaveBeenCalledWith(false);
    expect(setUp).toHaveBeenCalledTimes(1);
    expect(closed.mock.invocationCallOrder[0]).toBeLessThan(setUp.mock.invocationCallOrder[0]);
    expect(send).not.toHaveBeenCalled();
  });

  it.each([
    ["someone else's request", () => mount(hold, false, false, {}, { beforeSetup: SETUP })],
    ["a decided request", () => mount(denied, true, false, {}, { beforeSetup: SETUP })],
    ["a request whose time ran out", () => mount(gone, true, false, {}, { beforeSetup: SETUP })],
  ])("offers no setup on %s before setup", (_what, arrange) => {
    arrange();
    expect(document.querySelector("[data-needs-device], [data-before-setup]")).toBe(null);
  });

  it.each([
    ["approves with no reason", "approve" as Verdict, "", ""],
    ["denies with the reason typed, trimmed", "deny" as Verdict, "  walk cleanup  ", "walk cleanup"],
  ])("decides from the footer at once: %s", async (_what, verdict, typed, sent) => {
    const answer = { ...hold, state: verdict === "approve" ? "approved" : "denied" };
    send.mockResolvedValue(answer);
    mount(hold);
    if (typed) await userEvent.type(screen.getByLabelText(REASON_LABEL), typed);
    await press(verdict);
    await waitFor(() => expect(send).toHaveBeenCalledWith(hold, verdict, sent));
    expect(send).toHaveBeenCalledTimes(1);
    // A decision that landed says so in a toast, hands the record back and closes the dialog.
    await waitFor(() => expect(vi.mocked(notify.ok)).toHaveBeenCalledWith(verdict === "approve" ? approvedToast(hold) : deniedToast(hold)));
    expect(decided).toHaveBeenCalledWith(answer);
    expect(closed).toHaveBeenCalledWith(false);
    expect(screen.queryByRole("alert")).toBe(null);
  });

  it("disables both buttons and the close button while the answer is out, with the spinner on the one pressed", async () => {
    let land: (r: ApprovalRow) => void = () => undefined;
    send.mockReturnValue(new Promise<ApprovalRow>((ok) => { land = ok; }));
    mount(hold);
    await press("deny");
    const deny = foot().getByRole("button", { name: DENY });
    const approve = foot().getByRole("button", { name: APPROVE });
    for (const b of [deny, approve, within(dialog()).getByRole("button", { name: CLOSE })]) expect((b as HTMLButtonElement).disabled).toBe(true);
    expect(deny.getAttribute("aria-busy")).toBe("true");
    expect(deny.querySelector("[data-spinner]")).not.toBe(null);
    expect(approve.querySelector("[data-spinner]")).toBe(null);
    // Escape does not close the dialog on an answer that is still out.
    await userEvent.keyboard("{Escape}");
    expect(closed).not.toHaveBeenCalled();
    land({ ...hold, state: "denied" });
    await waitFor(() => expect(closed).toHaveBeenCalledWith(false));
  });

  it.each([
    ["the server did not answer", "approve" as Verdict, new ApiError("unreachable", 0, true), APPROVE_REQUEST + " not confirmed. Straza did not answer. The change may have been saved. Reload to check before trying again."],
    ["the server failed", "deny" as Verdict, new ApiError("the approval store is unavailable", 500), DENY_REQUEST + " refused: the approval store is unavailable. Fix what it names, then try again."],
    ["the lane worded a refusal", "approve" as Verdict, new DecideRefusal("The reason is longer than 500 bytes. Shorten it."), APPROVE_REQUEST + " refused. The reason is longer than 500 bytes. Shorten it."],
  ])("keeps the dialog open with the refusal above the footer when %s, and the buttons work again", async (_what, verdict, err, text) => {
    send.mockRejectedValue(err);
    mount(hold);
    await press(verdict);
    const block = await screen.findByRole("alert");
    expect(block.textContent).toBe(text);
    // The refusal sits outside the scrolling body, just above the footer.
    expect(block.closest("[data-slot=dialog-footer]")).toBe(null);
    expect(one("[data-slot=dialog-footer]").previousElementSibling!.contains(block)).toBe(true);
    expect(closed).not.toHaveBeenCalled();
    expect(decided).not.toHaveBeenCalled();
    expect(screen.getByLabelText(REASON_LABEL)).toBeTruthy();
    expect((foot().getByRole("button", { name: APPROVE }) as HTMLButtonElement).disabled).toBe(false);
    expect((foot().getByRole("button", { name: DENY }) as HTMLButtonElement).disabled).toBe(false);
    // A second press starts clean.
    send.mockResolvedValue({ ...hold, state: "approved" });
    await press("approve");
    await waitFor(() => expect(closed).toHaveBeenCalledWith(false));
  });

  it("says nothing when the session ended, since the session module signs the person out", async () => {
    send.mockRejectedValue(new ApiError("session expired", 401));
    mount(hold);
    await press("approve");
    await waitFor(() => expect(send).toHaveBeenCalled());
    expect(screen.queryByRole("alert")).toBe(null);
    expect(document.querySelector("[data-final]")).toBe(null);
    await waitFor(() => expect((foot().getByRole("button", { name: APPROVE }) as HTMLButtonElement).disabled).toBe(false));
  });

  // A stamp older than a day reads as a date, so the sentence the table builds now still matches when the case runs.
  const elsewhere: ApprovalRow = { ...base, state: "denied", decidedAt: "2026-10-01T09:00:00Z", decidedBy: "u-alice", decidedByName: "alice", channel: "phone", decidedReason: "not now" };
  it.each([
    ["it was decided elsewhere first and the lane re-reads it", "approve" as Verdict, new ApiError("already decided", 409), {}, alreadyDecided(elsewhere), true],
    ["it was decided elsewhere first and the lane cannot re-read", "deny" as Verdict, new ApiError("already decided", 409), { get: null }, refused(new ApiError("already decided", 409)), false],
    ["the window closed", "approve" as Verdict, new ApiError("the approval window closed", 410), {}, ENDED, false],
    ["it is no longer the reader's", "deny" as Verdict, new ApiError("you are not an approver for this request.", 403), {}, notYours("you are not an approver for this request"), false],
    ["the lane says it is settled", "approve" as Verdict, new DecideRefusal("This request is gone, so there is nothing left to decide here.", true), {}, "This request is gone, so there is nothing left to decide here.", false],
  ])("ends the decision with a final answer and Close alone when %s", async (_what, verdict, err, lane, sentence, handsBack) => {
    send.mockRejectedValue(err);
    getOne.mockResolvedValue(elsewhere);
    mount(hold, true, false, {}, lane as Lane);
    await press(verdict);
    const last = await waitFor(() => one("[data-final]"));
    expect(last.textContent).toBe(sentence);
    expect(last.getAttribute("role")).toBe("status");
    expect(one("[data-slot=dialog-footer]").contains(last)).toBe(true);
    expect(last.textContent).not.toMatch(/^Not (approved|denied)/);
    expect(screen.queryByLabelText(REASON_LABEL)).toBe(null);
    expect(document.querySelector("[data-covers]")).toBe(null);
    expect(foot().getAllByRole("button").map((b) => b.textContent)).toEqual([CLOSE]);
    expect(screen.queryByRole("alert")).toBe(null);
    expect(closed).not.toHaveBeenCalled();
    if (handsBack) expect(decided).toHaveBeenCalledWith(elsewhere);
    else expect(decided).not.toHaveBeenCalled();
  });

  it.each([
    ["approving a gateway hold", () => hold, "approve" as Verdict, IF_APPROVE],
    ["denying a gateway hold", () => hold, "deny" as Verdict, IF_DENY],
    ["approving a hook hold", () => onHook, "approve" as Verdict, IF_APPROVE],
    ["approving a ticket", () => ticket, "approve" as Verdict, IF_APPROVE],
    ["denying a ticket", () => ticket, "deny" as Verdict, IF_DENY],
  ])("explains what %s does behind the help of its row in Details", async (_what, pick, verdict, label) => {
    const r = pick();
    mount(r, false);
    expect(await helpText(within(fact(label)).getByRole("button", { name: "Help: " + label }))).toBe(decideHelp(verdict, r));
  });
});

// The foot says what a yes covers without a click. A record whose approval
// covers more than the call on the screen says so there, and never only
// behind the icon or in the fold.
describe("what the foot says a yes covers", () => {
  const PATHS = "This approval covers the tool and these paths and not the content.";
  const of = (patch: Partial<ApprovalRow>): ApprovalRow => ({ ...base, createdAt: at(-28), expiresAt: at(92), argsPreview: '{\n  "a": 2\n}', ...patch });
  const shell = { lane: "hook", summary: "shell.exec: make deploy", argsPreview: "make deploy" };
  const file = { lane: "hook", summary: "file.write: /w/b.txt", argsPreview: "/w/b.txt" };
  const chips = () => [...one("[data-covers]").querySelectorAll("[data-covers-chip]")].map((c) => c.textContent);

  it.each<[string, ApprovalRow, string[], boolean]>([
    ["a call bound to the call", of({ bindingScope: "call" }), ["this exact call", "once"], false],
    ["a command bound to the call", of({ bindingScope: "call", ...shell }), ["this exact command", "once"], false],
    ["a file write bound to the call", of({ bindingScope: "call", ...file }), ["this exact call", "once"], false],
    ["a call bound to the tool", of({ bindingScope: "tool_identity" }), ["this tool, any parameters", "once"], false],
    ["a command bound to the tool", of({ bindingScope: "tool_identity", ...shell }), ["this tool, any parameters", "once"], false],
    ["a write bound to its paths", of({ bindingScope: "paths", ...file }), ["these paths", "once"], true],
    ["a record with no scope", of({}), ["once"], false],
    ["a scope this page does not know", of({ bindingScope: "moon" }), ["once"], false],
  ])("%s", (_what, r, words, paths) => {
    for (const row of [r, { ...r, class: "ticket" }]) {
      const view = mount(row);
      expect(one("[data-covers]").firstElementChild!.textContent).toBe("Approving covers");
      expect(chips()).toEqual(words);
      expect(folded(one("[data-covers]"))).toBe(false);
      expect(one("[data-slot=dialog-footer]").contains(one("[data-covers]"))).toBe(true);
      expect(document.querySelector("[data-paths-line]")?.textContent ?? null).toBe(paths ? PATHS : null);
      view.unmount();
    }
  });

  it("warns by the tone of the chip where a yes covers any parameters, and nowhere else", () => {
    const tones = ["call", "tool_identity", "paths"].map((bindingScope) => {
      const view = mount(of({ bindingScope }));
      const tone = one("[data-covers] [data-covers-chip]").getAttribute("data-tone");
      view.unmount();
      return tone;
    });
    expect(tones).toEqual([null, "warn", null]);
  });

  it.each<[string, ApprovalRow]>([
    ["a held call", of({ bindingScope: "call" })],
    ["a held call bound to the tool", of({ bindingScope: "tool_identity" })],
    ["a held write bound to its paths", of({ bindingScope: "paths", ...file })],
    ["a call the agent does not wait for", of({ bindingScope: "call", class: "ticket" })],
  ])("gives the whole sentence for %s behind the icon beside the chips", async (_what, r) => {
    vi.mocked(getPolicy).mockReturnValue(new Promise(() => undefined));
    mount(r);
    expect(await helpText(within(one("[data-covers]")).getByRole("button", { name: "Help: Approving covers" }))).toBe(approveDoes(r, null));
  });

  // The reader answers on another device, or somebody else does, and the
  // window still says what that yes would cover.
  it.each<[string, () => unknown]>([
    ["someone else's request", () => mount(of({ bindingScope: "tool_identity" }), false)],
    ["a browser that is not set up", () => mount(of({ bindingScope: "tool_identity" }), true, false, {}, { beforeSetup: SETUP })],
    ["the reader's own request on a lane that cannot sign it", () => mount(of({ bindingScope: "tool_identity" }), true, false, {}, { needsDevice: true })],
  ])("says it on %s too", (_what, arrange) => {
    arrange();
    expect(chips()).toEqual(["this tool, any parameters", "once"]);
  });

  // The value stands in the table with the server's mark in the place of the secret.
  it("shows a secret that was redacted in its place in the table", () => {
    mount(of({ bindingScope: "call", argsPreview: '{\n  "to": "ops",\n  "body": "use [REDACTED] today"\n}' }));
    expect(one("[data-param=body] td").textContent).toBe("use [REDACTED] today");
    expect(folded(one("[data-param=body]"))).toBe(false);
  });
});

describe("what a yes and a no do", () => {
  const row = (patch: Partial<ApprovalRow>): ApprovalRow => ({ ...base, ...patch });
  const shell = { lane: "hook", summary: "shell.exec: make deploy ENV=staging" };
  const write = { lane: "hook", summary: "file.write: /w/b.txt" };

  it.each([
    ["a hold releases the one call", row({ bindingScope: "call" }), "1 hour", "The call runs once: now if the agent still waits, else when the agent sends it again."],
    ["a hold past the time the gateway holds a call names the agent's retry", row({ bindingScope: "call", createdAt: at(-600), expiresAt: at(3000) }), null, "The call runs once: now if the agent still waits, else when the agent sends it again."],
    ["a hold says the same whatever the rule binds", row({ bindingScope: "tool_identity" }), null, "The call runs once: now if the agent still waits, else when the agent sends it again."],
    ["a hold the hook raised runs on the agent's retry", row({ bindingScope: "call", ...shell }), null, "The call runs once, when the agent retries it soon after your yes."],
    ["a hook hold on an MCP call runs on the retry too", row({ lane: "hook" }), null, "The call runs once, when the agent retries it soon after your yes."],
    ["a ticket bound to the call covers that exact call", row({ class: "ticket", bindingScope: "call" }), "2 hours", "The agent's next try of this exact call runs once within 2 hours."],
    ["a ticket bound to a command covers that exact command", row({ class: "ticket", bindingScope: "call", ...shell }), "1 hour", "The agent's next try of this exact command runs once within 1 hour."],
    ["a ticket bound to the tool covers every call of it", row({ class: "ticket", bindingScope: "tool_identity" }), "2 hours", "The agent's next call of this tool runs once within 2 hours, whatever the parameters."],
    ["a ticket with no binding scope on the record claims neither", row({ class: "ticket" }), "2 hours", "The agent's next matching call runs once within 2 hours."],
    ["a command with no binding scope claims neither", row({ class: "ticket", ...shell }), "1 hour", "The agent's next matching call runs once within 1 hour."],
    ["an unread grant window is left out", row({ class: "ticket", bindingScope: "call" }), null, "The agent's next try of this exact call runs once."],
    ["a hook hold of a file write bound to the call runs on the retry", row({ bindingScope: "call", ...write }), null, "The call runs once, when the agent retries it soon after your yes."],
    ["a hook hold bound to the tool and its paths runs on the retry and says the content is not covered", row({ bindingScope: "paths", ...write }), null, "The call runs once, when the agent retries it soon after your yes. This approval covers the tool and these paths and not the content."],
    ["a ticket bound to the tool and its paths keeps its grant window", row({ class: "ticket", bindingScope: "paths", ...write }), "2 hours", "The agent's next matching call runs once within 2 hours. This approval covers the tool and these paths and not the content."],
    ["a ticket bound to the tool and its paths with an unread grant window leaves the window out", row({ class: "ticket", bindingScope: "paths", ...write }), null, "The agent's next matching call runs once. This approval covers the tool and these paths and not the content."],
    ["a hook hold of a web fetch bound to the paths says the same", row({ bindingScope: "paths", lane: "hook", summary: "net.fetch: https://a.example/x" }), null, "The call runs once, when the agent retries it soon after your yes. This approval covers the tool and these paths and not the content."],
  ])("%s", (_what, r, grant, sentence) => {
    expect(approveDoes(r, grant)).toBe(sentence);
  });

  // Only what is covered differs between the two scopes. A hold still runs
  // once, and a ticket still names its grant window.
  it.each([
    ["a hook hold", { ...write }, null, ["The call runs once", "when the agent retries it soon after your yes"]],
    ["a gateway hold", {}, null, ["The call runs once: now if the agent still waits, else when the agent sends it again."]],
    ["a ticket with its grant window", { class: "ticket", ...write }, "2 hours", ["runs once within 2 hours."]],
    ["a ticket with an unread grant window", { class: "ticket", ...write }, null, ["runs once."]],
  ])("keeps for the paths scope every fact the call scope shows: %s", (_what, patch, grant, facts) => {
    const call = approveDoes(row({ ...patch, bindingScope: "call" }), grant);
    const paths = approveDoes(row({ ...patch, bindingScope: "paths" }), grant);
    for (const fact of facts) {
      expect(call).toContain(fact);
      expect(paths).toContain(fact);
    }
    expect(paths.endsWith(" This approval covers the tool and these paths and not the content.")).toBe(true);
    expect(call).not.toContain("these paths");
    expect(paths).not.toContain("exact");
  });

  it.each([
    ["a denied hold stops the call on the line", row({}), "The call does not run. The agent is told who said no."],
    ["a denied ticket runs nothing", row({ class: "ticket" }), "Nothing runs. The agent is told who said no."],
  ])("%s", (_what, r, sentence) => {
    expect(denyDoes(r)).toBe(sentence);
  });

  it.each([
    ["a denied hold refuses the one call, and the next try asks again", row({}),
      "A denied request refuses this one call, and the same call later raises a new request. The audit chain records who denied it and the reason."],
    ["a denied ticket keeps the person's call refused in every session until its window closes", row({ class: "ticket", expiresAt: "2026-10-28T12:00:00Z" }),
      "A denied request keeps the same call from joe-java-developer-agent refused in every session until " + absTime("2026-10-28T12:00:00Z") +
      ", and no new request opens for it. The audit chain records who denied it and the reason."],
  ])("the deny help: %s", (_what, r, sentence) => {
    expect(decideHelp("deny", r)).toBe(sentence);
  });

  it.each([
    ["a gateway hold releases the one call", row({}),
      "Approving releases this one call. An agent that stopped waiting must send it again within the retry window the policy rule sets. After that the same call raises a new request."],
    ["a hook hold lets one retry run inside the rule's retry window", row(shell),
      "The hook refused the call at once and told the agent to retry it after a decision. Your yes lets one retry of the same call from the same session run, if it comes within the retry window the policy rule sets. A retry after that raises a new request."],
    ["a hook hold of a file write bound to the call lets one retry of the same call run", row({ bindingScope: "call", ...write }),
      "The hook refused the call at once and told the agent to retry it after a decision. Your yes lets one retry of the same call from the same session run, if it comes within the retry window the policy rule sets. A retry after that raises a new request."],
    ["a hook hold bound to the tool and its paths lets one retry of the tool on its paths run", row({ bindingScope: "paths", ...write }),
      "The hook refused the call at once and told the agent to retry it after a decision. Your yes lets one retry of this tool on these paths from the same session run, if it comes within the retry window the policy rule sets. A retry after that raises a new request."],
    ["a ticket is used by the first matching call", row({ class: "ticket" }),
      "An approval is used by the first matching call inside the grant window and then it is spent. The audit chain records the approval and the use as two records."],
  ])("the approve help: %s", (_what, r, sentence) => {
    expect(decideHelp("approve", r)).toBe(sentence);
  });

  it.each([
    ["a gateway hold runs now or on the agent's retry", row({}), "Approved. get-sum runs once for joe-java-developer-agent: now if the agent still waits, else when the agent sends it again."],
    ["a gateway hold past the time the gateway holds a call names the retry too", row({ createdAt: at(-600), expiresAt: at(3000) }), "Approved. get-sum runs once for joe-java-developer-agent: now if the agent still waits, else when the agent sends it again."],
    ["a hook hold runs on the agent's retry", row(shell), "Approved. make deploy ENV=staging runs for joe-java-developer-agent if the agent retries it soon."],
    ["a ticket may run once, whatever the lane", row({ class: "ticket", ...shell }), "Approved. make deploy ENV=staging may run once for joe-java-developer-agent."],
  ])("the approved toast: %s", (_what, r, sentence) => {
    expect(approvedToast(r)).toBe(sentence);
  });

  it.each([
    ["a gateway hold", row({ bindingScope: "call" }), "If you approve: The call runs once: now if the agent still waits, else when the agent sends it again. If you deny: The call does not run. The agent is told who said no."],
    ["a hook hold", row({ bindingScope: "call", ...shell }), "If you approve: The call runs once, when the agent retries it soon after your yes. If you deny: The call does not run. The agent is told who said no."],
    ["a hook hold bound to the tool and its paths", row({ bindingScope: "paths", ...write }), "If you approve: The call runs once, when the agent retries it soon after your yes. This approval covers the tool and these paths and not the content. If you deny: The call does not run. The agent is told who said no."],
  ])("joins both outcomes of %s into the one line a screen reader hears", (_what, r, sentence) => {
    expect(doesLine(r, null)).toBe(sentence);
  });

  it.each([
    ["a gateway hold says how long the call may wait", row({ createdAt: at(-28), expiresAt: at(92) }), DECIDE_BY_HELP_HOLD],
    ["a hook hold says the hook refused it and the agent retries", row({ createdAt: at(-28), expiresAt: at(92), ...shell }), DECIDE_BY_HELP_HOOK],
    ["a ticket says the agent will call again", row({ createdAt: at(-28), expiresAt: at(86400), class: "ticket" }), DECIDE_BY_HELP_TICKET],
  ])("the Decide by help of %s", async (_what, r, sentence) => {
    mount(r);
    expect(await helpText(screen.getByRole("button", { name: "Help: " + FACT_DECIDE_BY }))).toBe(sentence);
  });
});

// A held file, web fetch or subagent call binds the paths and the hash of
// its whole input, and its preview names the paths first, then the input.
describe("what an approval of a file, web fetch or subagent call covers", () => {
  const CUT_LINE = "This approval covers the whole content. Only part of it is shown.";
  const PATHS_LINE = "This approval covers the tool and these paths and not the content.";
  const write = (patch: Partial<ApprovalRow>): ApprovalRow => ({
    ...base, id: "apr_write", createdAt: at(-28), expiresAt: at(92), lane: "hook", summary: "file.write: /w/b.txt",
    argsPreview: '/w/b.txt\n\n{\n  "content": "#!/bin/sh\\necho start … echo end",\n  "file_path": "/w/b.txt"\n}',
    argsTruncated: true, argsBytes: 20480, argvHashPrefix: "9a1b2c3d4e5f", bindingScope: "call", ...patch,
  });
  const decidedWrite = write({ state: "approved", decidedAt: at(-60), decidedBy: "u-alice", decidedByName: "alice", channel: "console" });

  it.each([
    ["a cut write bound to the call", write({})],
    ["a cut read", write({ summary: "file.read: /w/b.txt" })],
    ["a cut search that names no path", write({ summary: "file.read" })],
    ["a cut edit", write({ summary: "file.edit: /w/b.txt" })],
    ["a cut web fetch", write({ summary: "net.fetch: https://a.example/x" })],
    ["a cut subagent call", write({ summary: "task.spawn" })],
    ["a cut ticket of a write", write({ class: "ticket" })],
    ["a decided cut write", decidedWrite],
  ])("says of %s that the approval covers the whole content, in the open, under the content and its size", (_what, r) => {
    mount(r, false);
    const cut = one("[data-params-cut]");
    expect(cut.textContent).toBe(CUT_LINE);
    expect(document.querySelectorAll("[data-params-cut]").length).toBe(1);
    expect(folded(cut)).toBe(false);
    expect(one("[data-stored]").nextElementSibling).toBe(one("[data-params-cut-size]"));
    expect(one("[data-params-cut-size]").nextElementSibling).toBe(cut);
  });

  it.each([
    ["a call bound to the call", "call", "What the agent passed to the tool, as Straza stored it, with secrets redacted. The approval covers this exact call: this tool with these parameters."],
    ["a call bound to the tool", "tool_identity", "What the agent passed to the tool, as Straza stored it, with secrets redacted. This policy rule binds the tool alone. The approval covers the tool whatever the parameters."],
    ["a call bound to the tool and its paths", "paths", "What the agent passed to the tool, as Straza stored it, with secrets redacted. " + PATHS_LINE],
  ])("says behind the help of the stored JSON what it is, for %s", async (_what, scope, sentence) => {
    mount(write({ bindingScope: scope, argsTruncated: false }), false);
    expect(await helpText(within(fact(SHOW_JSON)).getByRole("button", { name: "Help: " + SHOW_JSON }))).toBe(sentence);
  });

  it.each([
    ["a write shown whole", () => write({ argsTruncated: false })],
    ["a cut write bound to the tool and its paths", () => write({ bindingScope: "paths" })],
    ["a cut write whose record carries no binding scope", () => write({ bindingScope: undefined })],
    ["a cut call of a tool Straza does not classify", () => write({ summary: "other: NewHarnessTool" })],
    ["a cut MCP call", () => ({ ...hold, argsTruncated: true, argsBytes: 9000 })],
    ["a cut command", () => ({ ...onHook, argsTruncated: true, argsBytes: 9000, bindingScope: "call" })],
    ["a write with no preview", () => write({ argsPreview: undefined, argsTruncated: undefined, argsBytes: undefined })],
    ["a tool whose name only starts as one of them", () => write({ summary: "file.writer: /w/b.txt" })],
  ])("says no cut line under %s", (_what, pick) => {
    mount(pick(), false);
    expect(document.querySelector("[data-params-cut]")).toBe(null);
    expect(dialog().textContent).not.toContain(CUT_LINE);
  });

  // A person must see the content before approving it, so it stands in the
  // open for every kind of call and every scope.
  it.each([
    ["a write", write({ argsTruncated: false })],
    ["a cut write", write({})],
    ["a read", write({ summary: "file.read: /w/b.txt" })],
    ["a search that names no path", write({ summary: "file.read" })],
    ["a web fetch", write({ summary: "net.fetch: https://a.example/x" })],
    ["a subagent call", write({ summary: "task.spawn" })],
    ["a ticket of a write", write({ class: "ticket" })],
    ["a write bound to the tool and its paths", write({ bindingScope: "paths", argsPreview: "/w/b.txt", argsTruncated: false })],
    ["a write whose record carries no binding scope", write({ bindingScope: undefined })],
    ["a call of a tool Straza does not classify", write({ summary: "other: NewHarnessTool" })],
    ["an MCP call whose arguments stand as text", write({ lane: "gateway", summary: "mcp.call demo-tools:get-sum" })],
    ["a decided write", decidedWrite],
    ["an expired write", write({ state: "expired", createdAt: at(-7320), expiresAt: at(-7200) })],
  ])("shows the content of %s with no fold to open", (_what, r) => {
    mount(r);
    expect(one("[data-stored]").textContent).toBe(r.argsPreview);
    expect(folded(one("[data-stored]"))).toBe(false);
  });

  it.each([
    ["a hook hold bound to the tool and its paths", () => write({ bindingScope: "paths", argsPreview: "/w/b.txt", argsTruncated: false }), "The call runs once, when the agent retries it soon after your yes. " + PATHS_LINE],
    ["a hook hold bound to the call", () => write({}), "The call runs once, when the agent retries it soon after your yes."],
  ])("says what a yes to %s does, in Details and to a screen reader", (_what, pick, sentence) => {
    const r = pick();
    mount(r);
    expect(one("[data-if=approve] p").textContent).toBe(sentence);
    expect(document.getElementById(dialog().getAttribute("aria-describedby")!)?.textContent).toBe(doesLine(r, null));
  });
});

// An agent can pad a call so that one argument falls into the part that is
// left out. The size stands under the parameters, in the open.
describe("the cut size of the parameters", () => {
  const SIZE = "Cut from 3190 bytes.";
  const HASH = "sha256 2f9c1a7e…";
  const ELIDED = "echo start ...[1154 bytes elided]... echo end";
  const cut = (patch: Partial<ApprovalRow>): ApprovalRow => ({
    ...base, id: "apr_cut", createdAt: at(-28), expiresAt: at(92), argsPreview: JSON.stringify({ script: ELIDED, shell: "sh" }, null, 2),
    argsTruncated: true, argsBytes: 3190, argvHashPrefix: "2f9c1a7e", bindingScope: "call", ...patch,
  });
  const MIDDLE = '{\n  "a": 1,\n  "b": "x\n...[1154 bytes elided]...\n  "z": 2\n}';

  it.each([
    ["an MCP call drawn as a table", cut({}), "[data-params]"],
    ["a ticket", cut({ class: "ticket" }), "[data-params]"],
    ["a call with nested parameters", cut({ argsPreview: JSON.stringify({ options: { script: ELIDED } }, null, 2) }), "[data-params]"],
    ["a call with a file that says how many values are not shown", cut({ argsPreview: JSON.stringify({ file: "app.aab, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de", "…": "12 more values are not shown" }, null, 2) }), "[data-params]"],
    ["a decided MCP call", cut({ state: "approved", decidedAt: at(-60), decidedBy: "u-alice", decidedByName: "alice", channel: "console" }), "[data-params]"],
    ["a file read whose preview is a JSON object", cut({ lane: "hook", summary: "file.read" }), "[data-params]"],
    ["an MCP call cut in the middle", cut({ argsPreview: MIDDLE }), "[data-stored]"],
    ["a call that does not say what is missing", cut({ argsPreview: '{\n  "shell": "sh"\n}' }), "[data-stored]"],
    ["a call whose preview is a JSON list", cut({ argsPreview: "[1,2]" }), "[data-stored]"],
    ["a file write", cut({ lane: "hook", summary: "file.write: /w/b.txt", argsPreview: "/w/b.txt\n\n{\n  \"content\": \"a" }), "[data-stored]"],
    ["a command", cut({ lane: "hook", summary: "shell.exec: printf lf-q4-x", argsPreview: "printf lf-q4-x" }), "[data-command]"],
    ["a command that reads as parameters", cut({ lane: "hook", summary: "shell.exec: x" }), "[data-command]"],
  ])("is said of %s without a click, once, right under it, with a mark over it", (_what, r, over) => {
    mount(r, false);
    const size = one("[data-params-cut-size]");
    expect(size.textContent).toBe(SIZE);
    expect(folded(size)).toBe(false);
    expect(one(over).nextElementSibling).toBe(size);
    // A long table ends below the edge of the window, so a mark stands over it too.
    const mark = one(over).previousElementSibling as HTMLElement;
    expect([mark.textContent, mark.getAttribute("data-tone")]).toEqual(["cut", "warn"]);
    expect(mark.hasAttribute("data-cut-mark")).toBe(true);
    expect(one("[data-hash]").textContent).toBe(HASH);
    expect((dialog().textContent as string).split(SIZE).length - 1).toBe(1);
  });

  it("draws a shortened value with its mark as it is, and the line that counts the values left out", () => {
    const view = mount(cut({}), false);
    expect(one("[data-param='script'] td:last-child").textContent).toBe(ELIDED);
    view.unmount();
    mount(cut({ argsPreview: JSON.stringify({ a: 1, "…": "12 more values are not shown" }, null, 2) }));
    expect(one("[data-param='…'] td").textContent).toBe("12 more values are not shown");
    expect(folded(one("[data-param='…']"))).toBe(false);
  });

  // An empty object that is called cut is no call without parameters.
  it("does not say that a cut call has no parameters", () => {
    mount(cut({ argsPreview: "{}" }), false);
    expect(one("[data-params-none]").textContent).toBe(PARAMS_NONE);
    expect(one("[data-params-cut-size]").textContent).toBe(SIZE);
  });

  it.each([
    ["an MCP call shown whole", cut({ argsTruncated: false })],
    ["arguments shown whole as text", cut({ argsTruncated: false, argsPreview: "[1,2]" })],
    ["a call with no preview", cut({ argsPreview: undefined, argsTruncated: undefined, argsBytes: undefined })],
  ])("is not said of %s", (_what, r) => {
    mount(r, false);
    expect(document.querySelector("[data-params-cut-size], [data-cut-mark]")).toBe(null);
    expect(dialog().textContent).not.toContain("Cut from");
  });
});

describe("who can decide when the rule names the sponsor and a role", () => {
  const waits: ApprovalRow = { ...base, username: "ines-release-engineer-agent", approverUsers: ["tomas"], approverRoles: ["sec-approvers"] };
  const decided: ApprovalRow = { ...waits, state: "approved" };

  it.each([
    ["a holder of the role who is not the sponsor reads as a holder and is told who the sponsor is", waits, { user: "alice", roles: ["sec-approvers"] }, true, "You, as a holder of sec-approvers, or tomas, the sponsor. The first to answer decides."],
    ["the sponsor reads as the sponsor and is told the role", waits, { user: "tomas", roles: [] }, true, "You, as the sponsor, or anyone holding sec-approvers. The first to answer decides."],
    ["a sponsor who also holds the role reads as the sponsor", waits, { user: "tomas", roles: ["sec-approvers"] }, true, "You, as the sponsor, or anyone holding sec-approvers. The first to answer decides."],
    ["a reader who is neither is told who decides and that it is not them", waits, { user: "marta", roles: [] }, false, "tomas, as ines-release-engineer-agent's sponsor, or anyone holding sec-approvers. Not you."],
    ["a decided request names the sponsor and the role and speaks to no reader", decided, { user: "alice", roles: ["sec-approvers"] }, false, "tomas, as ines-release-engineer-agent's sponsor, or anyone holding sec-approvers."],
  ])("%s", (_what, r, reader, isMine, sentence) => {
    expect(whoLine(r, reader, {}, isMine, false)).toBe(sentence);
  });
});

describe("accessible approval outcomes", () => {
  it("describes a waiting request by what a yes and a no do", () => {
    const waits = { ...base, createdAt: at(-28), expiresAt: at(92) };
    mount(waits);
    const id = dialog().getAttribute("aria-describedby");
    expect(document.getElementById(id!)?.textContent).toBe(doesLine(waits, null));
  });

  it.each([
    [{ state: "approved", class: "hold" }, /^Approved by alice from the console\.$/],
    [{ state: "denied", channel: "slack", decidedReason: "walk cleanup" }, /^Denied by alice from Slack\. Their reason: “walk cleanup”\.$/],
    [{ state: "approved", class: "hold", decidedReason: "Looks fine." }, /^Approved by alice from the console\. Their reason: “Looks fine\.”$/],
    [{ state: "approved", class: "ticket", grantExpiresAt: "2099-01-01T00:00:00Z" }, /^Approved by alice from the console\. .+ left for the same call\.$/],
    [{ state: "approved", class: "ticket", consumedAt: "2026-01-01T00:00:00Z", consumedBy: "session-used" }, /^Used by session \S+, .+\.$/],
    [{ state: "approved", class: "ticket", grantExpiresAt: "2020-01-01T00:00:00Z" }, /^Expired: approved by alice, never used\.$/],
  ] as const)("announces the stored outcome and grant phase %j as whole sentences", (patch, sentence) => {
    mount({ ...base, ...patch, decidedBy: "alice" });
    const id = dialog().getAttribute("aria-describedby");
    const text = document.getElementById(id!)?.textContent || "";
    expect(text).toMatch(sentence);
    expect(text).not.toMatch(/\. [a-z]/);
    expect(text).not.toContain(" · ");
    expect(text).not.toContain("nobody decided");
    expect(text).not.toContain("so the call was denied");
  });
});
