import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { DraftPublish } from "./draft-publish";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, type Draft, type DraftFinding, type DraftPublished, type DraftVerdict } from "@/lib/api";
import { publishDraft } from "@/lib/drafts-api";
import { AGENT_LOOSENS, AGENT_WIDENS, BLOCKED, NOT_PUBLISHED, agentWrote } from "@/lib/drafts-words";
import { notify } from "@/lib/notify";
import { snapshot } from "@/lib/session";
import { ALICE, CODEX_CALLS, COVERS_DETAIL, CUT_RISK, DETAIL, DRAFT_22, DRAFT_86, DRAFT_87, DRAFT_91, ELEVENLABS_TOOLS, GUARD_22, HOST_RISK, LOCAL_22, OWN_REACH_RISK, REACH_RISK, VERDICT, oldServer, role } from "@/test/drafts-fixture";

// The publish dialog: its title and the chips that count what the draft
// does, one row per address with its field or its tick, every other line
// once under the name of its object with the facts the Checks table draws
// for it or the server's sentence, Cancel first, Publish off until nothing
// is open, the body echoing each line's key and own typed text from the
// verdict on screen, and every refusal shown as the server answered it. The
// files a server may send and its sign-in are in draft-signin.test.tsx.

vi.mock("@/lib/drafts-api", async (orig) => ({ ...(await orig<typeof import("@/lib/drafts-api")>()), publishDraft: vi.fn() }));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), snapshot: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn(), undo: vi.fn() } }));

const PUBLISHED: DraftPublished = {
  draft: { ...DETAIL.draft, state: "published" },
  snapshot: "3be0a1ff",
  servers: [{ name: "github", change: "created", status: "starting" }],
  next: ["Each person runs straza connect github."],
};

// The risks of a newer server, which groups them. The object type is an
// invented one, so a noun the console hardcoded would not match.
const risk = (key: string, code: string, object: string, over: Partial<DraftFinding> = {}): DraftFinding =>
  ({ code, class: "risk", ack: "tick", object, key, sentence: key + " widens access.", ...over });
const REMOVAL = risk("k-rm", "server.removal", "App/legacy-desk", {
  ack: "typed", typed: "legacy-desk",
  sentence: "Publishing removes legacy-desk: its access rows, its stored secrets and every person's connection go, with the roles it owns and its admin role.",
});
const set = (i: number) => risk("k-set-" + i, "policy.guardrail-changed", "PolicySet/desk-" + i + "-access", { ack: "typed", typed: "desk-" + i + "-access", group: "policy.guardrail-changed" });
const SETS = Array.from({ length: 20 }, (_, i) => set(i + 1));
const wider = (r: string) => risk("k-wide-" + r, "role.covers-wider", "Role/" + r, { group: "role.covers-wider", sentence: r + " will reach 2 more tickets on desk: T-1 and T-2." });
const LOOSEN = risk("k-loosen", "agent.guardrail", "PolicySet/agent-guardrails", {
  ack: "typed", typed: "agent-guardrails",
  sentence: "This draft turns off agent-guardrails, so joe-java-developer-agent deploys with no ticket.",
});

function mount(verdict: DraftVerdict = VERDICT, draft: Draft = DETAIL.draft) {
  const onPublished = vi.fn();
  const onVerdict = vi.fn();
  const onOpenChange = vi.fn();
  const onRefused = vi.fn();
  const ui = (v: DraftVerdict) => (
    <TooltipProvider>
      <DraftPublish draft={draft} verdict={v} open onOpenChange={onOpenChange} onPublished={onPublished} onVerdict={onVerdict} onRefused={onRefused} />
    </TooltipProvider>
  );
  const { rerender } = render(ui(verdict));
  return { onPublished, onVerdict, onOpenChange, onRefused, reverdict: (v: DraftVerdict) => rerender(ui(v)) };
}

const dialog = () => screen.getByRole("dialog");
const publishButton = () => within(dialog()).getByRole("button", { name: "Publish" }) as HTMLButtonElement;
const field = (name: string) => within(dialog()).getByRole("textbox", { name });
const actWith = (text: string) => [...document.querySelectorAll<HTMLElement>("[data-act]")].find((el) => el.textContent?.includes(text)) as HTMLElement;
const address = (host: string) => (document.querySelector('[data-address="' + host + '"]') as HTMLElement).closest("[data-act]") as HTMLElement;
// others are the parts under the addresses: the name or the heading of each,
// and the facts its rows draw.
const others = () => [...document.querySelectorAll<HTMLElement>("[data-other]")].map((o) => [o.querySelector("h3")?.textContent || null, [...o.querySelectorAll("[data-object] > *")].map((x) => x.textContent), facts(o)]);
const facts = (b: HTMLElement) => [...b.querySelectorAll("[data-block-fact]")].map((f) => f.getAttribute("data-block-fact"));
const ruleTags = (el: HTMLElement) => [...el.querySelectorAll("[data-rule-tag]")].map((t) => [t.textContent, t.getAttribute("title")]);
const sign = () => document.querySelector("[data-sign]")?.textContent ?? null;
const chips = () => [...document.querySelectorAll("[data-publish-chips] > *")].map((c) => c.textContent);
const left = () => document.querySelector("[data-open]")?.textContent;
const undo = () => document.querySelector("[data-undo]")?.textContent ?? null;
// CHIPS are what publishing the fixture's draft does to its objects.
const CHIPS = ["new", "1 MCP server", "1 role", "1 policy", "changed", "1 MCP server", "2 roles", "1 policy", "removed", "1 MCP server"];
// tickOf is the box whose label holds text, which a tick's label must say.
const tickOf = (text: string) => within(dialog()).getByRole("checkbox", { name: (n) => n.includes(text) }) as HTMLInputElement;

describe("the publish dialog", () => {
  beforeEach(() => {
    vi.mocked(publishDraft).mockReset();
    vi.mocked(snapshot).mockReturnValue({ user: "alice", roles: [], grants: "full", expiresIn: 300, sessionID: null });
  });

  it("titles a draft of several objects by its number, counts what it does, shows its address once, and lands its focus on Cancel", () => {
    mount();
    expect(within(dialog()).getByRole("heading", { level: 2 }).textContent).toBe("Publish draft 41");
    expect(chips().slice(0, CHIPS.length)).toEqual(CHIPS);
    expect(within(address("api.githubcopilot.com")).getByRole("textbox")).toBe(field("Type the address api.githubcopilot.com"));
    expect(field("Type the address api.githubcopilot.com").getAttribute("placeholder")).toBe("Type the address");
    expect(within(actWith(REACH_RISK.sentence)).getByRole("checkbox")).toBe(tickOf(REACH_RISK.sentence));
    expect(document.querySelectorAll("[data-act]").length).toBe(2);
    expect(undo()).toBe("Publishing the old version again does not undo it.");
    expect(document.activeElement).toBe(within(dialog()).getByRole("button", { name: "Cancel" }));
  });

  // The full sentence of the address is behind the (i) of its row.
  it("keeps the server's sentence of an address behind its help", async () => {
    mount();
    await userEvent.click(within(address("api.githubcopilot.com")).getByRole("button", { name: "Help: api.githubcopilot.com" }));
    expect((await screen.findAllByText(HOST_RISK.sentence)).length).toBeGreaterThan(0);
  });

  // The dialog opens from a mouse press on Save and publish, and a browser
  // draws no focus-visible ring on a focus that follows a mouse press, so
  // Cancel carries its ring on any focus.
  it("rings Cancel when it takes the focus the dialog opens with", () => {
    mount();
    const cancel = within(dialog()).getByRole("button", { name: "Cancel" });
    expect(document.activeElement).toBe(cancel);
    expect(cancel.className.split(" ")).toEqual(expect.arrayContaining(["focus:border-ring", "focus:ring-[3px]", "focus:ring-ring/50"]));
  });

  it("tells the agent's sponsor that another admin publishes it while second-person publishing is on", () => {
    mount();
    expect(sign()).toBe("You sponsor joe-java-developer-agent. When second-person publishing is on, another admin must publish this.");
  });

  it("keeps Publish off until nothing is open, says what is left and marks a match", async () => {
    mount();
    expect([publishButton().disabled, left()]).toEqual([true, "1 address and 1 role are open"]);
    await userEvent.type(field("Type the address api.githubcopilot.com"), "API.githubcopilot.com");
    expect(address("api.githubcopilot.com").querySelector("[data-matched]")).toBeTruthy();
    expect([publishButton().disabled, left()]).toEqual([true, "1 role is open"]);
    await userEvent.click(tickOf(REACH_RISK.sentence));
    expect([publishButton().disabled, left()]).toEqual([false, ""]);
  });

  // The address the draft holds is shown as it is, so one letter off stands
  // out, and only that text confirms it.
  it("shows an address that is one letter off as it is, and refuses the address the person had in mind", async () => {
    const doc = (DETAIL.draft.items[0].doc as string).replaceAll("api.githubcopilot.com", "api.githubcopiIot.com");
    const host = "api.githubcopiiot.com";
    mount({ ...VERDICT, risks: [{ ...HOST_RISK, typed: host }] }, { ...DETAIL.draft, items: [{ ...DETAIL.draft.items[0], doc }] });
    const row = address(host);
    expect(row.querySelector("[data-host]")?.textContent).toBe(host);
    await userEvent.type(field("Type the address " + host), "api.githubcopilot.com");
    expect(row.querySelector("[data-typed-wrong]")?.textContent).toBe("That is not " + host + ". Type " + host + " to confirm.");
    expect([publishButton().disabled, left()]).toEqual([true, "1 address is open"]);
    await userEvent.click(publishButton());
    expect(publishDraft).not.toHaveBeenCalled();
  });

  it("asks one tick for a lone widening line, labelled with its sentence under its object, and says publishing the old version undoes it", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    const line = wider("desk-sales");
    mount({ ...VERDICT, risks: [line] });
    expect(others()).toEqual([[null, ["desk-sales"], ["role.covers-wider"]]]);
    expect(tickOf(line.sentence).getAttribute("aria-labelledby")).toBeTruthy();
    expect(undo()).toBe("Publishing the old version again undoes it.");
    await userEvent.click(tickOf(line.sentence));
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", { revision: 2, risk_digest: VERDICT.risk_digest, ticked: ["k-wide-desk-sales"], typed: {} });
  });

  it("keeps a line of a kind it does not know as a row with the server's sentence and its own tick", async () => {
    const line = risk("k-future", "future.code", "App/github", { sentence: "github does something new." });
    mount({ ...VERDICT, risks: [HOST_RISK, line] });
    // The draft holds several servers, so the name stands above the part.
    expect(document.querySelector("[data-server-part=github] [data-object]")?.textContent).toBe("github");
    expect(others()).toEqual([[null, [], ["future.code"]]]);
    expect(tickOf(line.sentence).checked).toBe(false);
    expect(left()).toBe("1 address and 1 MCP server are open");
  });

  it("types a removal by its name, a group by its count once, and ticks a widening group once", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    const roles = ["desk-a", "desk-b", "desk-c"].map(wider);
    mount({ ...VERDICT, risks: [...roles, ...SETS, REMOVAL] });
    expect(chips()).toEqual(expect.arrayContaining(CHIPS));
    const names = (list: DraftFinding[]) => list.map((f) => (f.object as string).split("/")[1]);
    expect(others()).toEqual([
      [null, ["legacy-desk"], ["server.removal"]],
      ["Loosens 20 policies", names(SETS), SETS.map((f) => f.code)],
      ["Widens 3 roles", ["desk-a", "desk-b", "desk-c"], roles.map((f) => f.code)],
    ]);
    const [rm, sets, wide] = [...document.querySelectorAll<HTMLElement>("[data-act]")];
    expect(rm.textContent).toContain(REMOVAL.sentence);
    expect([rm, sets, wide].map((a) => a.className.includes("bg-danger-bg"))).toEqual([true, false, false]);
    expect(left()).toBe("1 MCP server, 20 policies and 3 roles are open");

    await userEvent.type(field("Type legacy-desk to confirm"), "legacy-desk");
    await userEvent.type(field("Type 20 to confirm"), "21");
    expect(sets.querySelector("[data-typed-wrong]")?.textContent).toBe("That is not 20. Type 20 to confirm.");
    await userEvent.click(within(wide).getByRole("checkbox"));
    expect(publishButton().disabled).toBe(true);
    await userEvent.clear(field("Type 20 to confirm"));
    await userEvent.type(field("Type 20 to confirm"), "20");
    expect(sets.querySelector("[data-typed-wrong]")).toBeNull();
    expect(sets.querySelector("[data-matched]")).toBeTruthy();
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", {
      revision: 2, risk_digest: VERDICT.risk_digest,
      ticked: [...roles, ...SETS, REMOVAL].map((f) => f.key),
      typed: Object.fromEntries([...SETS, REMOVAL].map((f) => [f.key, f.typed])),
    });
  });

  it("types a group of one line by that line's name", () => {
    mount({ ...VERDICT, risks: [set(7)] });
    expect(field("Type desk-7-access to confirm")).toBeTruthy();
    expect(within(dialog()).queryByRole("textbox", { name: "Type 1 to confirm" })).toBeNull();
  });

  it("keeps Publish off for a block with a line this reader cannot read, and says who can publish", async () => {
    mount({ ...VERDICT, risks: [REACH_RISK, CUT_RISK, { ...set(2), typed: undefined }, set(3)] });
    await userEvent.click(tickOf(REACH_RISK.sentence));
    const blocked = [...document.querySelectorAll("[data-blocked]")];
    expect(blocked.map((p) => p.textContent)).toEqual([BLOCKED, BLOCKED]);
    expect(within(dialog()).queryByRole("textbox")).toBeNull();
    expect([publishButton().disabled, left()]).toEqual([true, "1 line and 2 policies are open"]);
    await userEvent.click(publishButton());
    expect(publishDraft).not.toHaveBeenCalled();
  });

  it("shows an agent's self-loosening loud, accepted by the set's name, and names the sponsor who accepts it", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    mount({ ...VERDICT, risks: [LOOSEN] });
    const loud = actWith(AGENT_LOOSENS);
    expect(loud.querySelector("[data-act-title]")?.textContent).toBe(AGENT_LOOSENS);
    expect(loud.className).toContain("bg-danger-bg");
    expect(loud.textContent).toContain(agentWrote("joe-java-developer-agent"));
    expect(agentWrote("joe-java-developer-agent")).toBe("joe-java-developer-agent wrote this draft to loosen its own rules.");
    expect(loud.textContent).toContain(LOOSEN.sentence);
    expect(sign()).toBe("You sponsor joe-java-developer-agent. When second-person publishing is on, another admin must publish this.");
    await userEvent.type(field("Type agent-guardrails to accept it"), "agent-guardrail-x");
    expect(loud.querySelector("[data-typed-wrong]")?.textContent).toBe("That is not agent-guardrails. Type agent-guardrails to accept it.");
    await userEvent.clear(field("Type agent-guardrails to accept it"));
    await userEvent.type(field("Type agent-guardrails to accept it"), "agent-guardrails");
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", { revision: 2, risk_digest: VERDICT.risk_digest, ticked: ["k-loosen"], typed: { "k-loosen": "agent-guardrails" } });
  });

  it("follows a line that names its rules with one tag per rule titled with its calls, in the agent's block and in a tick", () => {
    mount(DRAFT_22.verdict, DRAFT_22.draft);
    const loud = actWith(AGENT_LOOSENS);
    expect(loud.textContent).toContain(agentWrote("juno"));
    expect(loud.textContent).toContain(GUARD_22.sentence);
    expect(ruleTags(loud)).toEqual(CODEX_CALLS);
    const ticked = actWith(LOCAL_22.sentence);
    expect(ruleTags(ticked)).toEqual([CODEX_CALLS[0], CODEX_CALLS[1], ["codex-gone", null]]);
    expect(tickOf(LOCAL_22.sentence)).toBe(within(ticked).getByRole("checkbox"));
  });

  it("draws a line with no rules as before, with no tag", () => {
    mount(oldServer(DRAFT_22).verdict, DRAFT_22.draft);
    expect(actWith(AGENT_LOOSENS).textContent).toContain(GUARD_22.sentence);
    expect(actWith(LOCAL_22.sentence).querySelector('[data-block-fact="policy.local-allow"]')?.textContent).toBe(LOCAL_22.sentence);
    expect(document.querySelector("[data-rule-tag]")).toBeNull();
  });

  it("shows an agent's widening of its own reach loud, accepted by the server's name", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    mount({ ...VERDICT, risks: [OWN_REACH_RISK] });
    const loud = actWith(AGENT_WIDENS);
    expect(loud.className).toContain("bg-danger-bg");
    expect(loud.textContent).toContain("joe-java-developer-agent wrote this draft to widen its own reach.");
    expect(loud.textContent).toContain(OWN_REACH_RISK.sentence);
    expect(sign()).toBe("You sponsor joe-java-developer-agent. When second-person publishing is on, another admin must publish this.");
    expect(publishButton().disabled).toBe(true);
    await userEvent.type(field("Type github to accept it"), "github");
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", { revision: 2, risk_digest: VERDICT.risk_digest, ticked: ["k-own-reach"], typed: { "k-own-reach": "github" } });
  });

  it("never says the publisher accepted a self-loosening this reader cannot type", () => {
    mount({ ...VERDICT, risks: [{ ...LOOSEN, typed: undefined }] });
    expect(actWith(AGENT_LOOSENS).querySelector("[data-blocked]")).toBeTruthy();
    expect(sign()).toBe("You sponsor joe-java-developer-agent. When second-person publishing is on, another admin must publish this.");
  });

  // The server reads a draft any agent revised as an agent's draft and bars
  // the sponsor of every agent author, so the dialog reads every author.
  it("names the agent that revised a person's draft and tells its sponsor", () => {
    const carol = { ...ALICE, user_id: "u-carol", username: "carol" };
    mount({ ...VERDICT, risks: [LOOSEN] }, { ...DETAIL.draft, authors: [carol, ...DETAIL.draft.authors] });
    expect(actWith(AGENT_LOOSENS).textContent).toContain(agentWrote("joe-java-developer-agent"));
    expect(sign()).toBe("You sponsor joe-java-developer-agent. When second-person publishing is on, another admin must publish this.");
  });

  it("asks for both fields of two groups with the same count", async () => {
    const wide = ["a", "b"].map((s) => risk("k-scope-" + s, "server.scopes-wider", "App/desk-" + s, { ack: "typed", typed: "desk-" + s, group: "server.scopes-wider" }));
    mount({ ...VERDICT, risks: [set(1), set(2), ...wide] });
    const fields = within(dialog()).getAllByRole("textbox", { name: "Type 2 to confirm" });
    expect(fields.length).toBe(2);
    await userEvent.type(fields[0], "2");
    expect(publishButton().disabled).toBe(true);
    await userEvent.type(fields[1], "2");
    expect(publishButton().disabled).toBe(false);
  });

  it("asks for a removed server and a loosened set of the same name each in its own field", async () => {
    const removal = risk("k-rm-desk", "server.removal", "App/desk", { ack: "typed", typed: "desk" });
    mount({ ...VERDICT, risks: [removal, { ...LOOSEN, object: "PolicySet/desk", typed: "desk" }] });
    await userEvent.type(field("Type desk to confirm"), "desk");
    expect(publishButton().disabled).toBe(true);
    await userEvent.type(field("Type desk to accept it"), "desk");
    expect(publishButton().disabled).toBe(false);
  });

  it("names a publisher who sponsors nobody plainly", () => {
    mount({ ...VERDICT, risks: [LOOSEN] }, { ...DETAIL.draft, authors: [ALICE] });
    expect(sign()).toBeNull();
    expect(actWith(AGENT_LOOSENS).textContent).toContain(agentWrote(null));
  });

  it("says who holds the roles, and nothing for a reader the server hid rows from", () => {
    const { reverdict } = mount();
    expect(document.querySelector("[data-affected]")).toBeNull();
    const gain = (r: string, n: number) => ({ role: r, server: "github", tool: "get_me", holders_count: n, before: "not-reachable" as const, after: "runs" as const });
    const all = ["github-readers", "demo-tools-readers", "secret-role"];
    reverdict({ ...VERDICT, gains: [gain(all[0], 0), gain(all[1], 3), gain(all[2], 0)] });
    expect(document.querySelector("[data-affected]")?.textContent).toBe("3 people have the roles");
    reverdict({ ...VERDICT, gains: [gain(all[0], 0), gain(all[1], 0), gain(all[2], 0)] });
    expect(document.querySelector("[data-affected]")?.textContent).toBe("nobody has the roles yet");
    reverdict({ ...VERDICT, gains: [gain(all[0], 0), gain(all[1], 3), gain(all[2], 0)], info: [{ code: "info.gains-hidden", class: "info", key: "k-h", sentence: "2 rows under Access after publishing are on servers you cannot read, so this view leaves them out. Ask an administrator for the scope apps:read to see them." }] });
    expect(document.querySelector("[data-affected]")).toBeNull();
  });

  it("publishes a draft with no line to confirm at once, and never calls a removal live", () => {
    mount({ ...VERDICT, risks: [], gains: [] }, { ...DETAIL.draft, items: [DETAIL.draft.items[6]] });
    expect(chips()).toEqual(["removed", "1 MCP server"]);
    expect(dialog().textContent).not.toContain("live");
    expect([publishButton().disabled, left()]).toEqual([false, ""]);
  });

  it("has an empty part between the head and the buttons for a draft with nothing to say, and hides it", () => {
    mount({ ...DRAFT_22.verdict, risks: [], gains: [] }, { ...DRAFT_22.draft, authors: [ALICE] });
    const middle = dialog().querySelector(".overflow-y-auto") as HTMLElement;
    expect([middle.childNodes.length, middle.className.includes("empty:hidden")]).toEqual([0, true]);
  });

  it("sends the revision, the digest and every key as the verdict gave them, and hands the answer on", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    const { onPublished } = mount();
    await userEvent.type(field("Type the address api.githubcopilot.com"), "Api.GithubCopilot.com");
    await userEvent.click(tickOf(REACH_RISK.sentence));
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", { revision: 2, risk_digest: VERDICT.risk_digest, ticked: ["k-host", "k-reach"], typed: { "k-host": "api.githubcopilot.com" } });
    await waitFor(() => expect(onPublished).toHaveBeenCalledWith(PUBLISHED));
  });

  const refusals: [string, number, unknown][] = [
    ["the second-person rule", 409, { error: "You changed this draft, and this deployment needs a second person to publish a change that widens access (admin.secondPerson). Ask another administrator with standing over every object in it to review and publish it.", code: "second_person" }],
    ["the standing of an item", 403, { error: "You cannot publish draft 41: this draft also changes policy sets, which needs the scope policy:write." }],
    ["an agent", 403, { error: "This identity is an agent, and an agent cannot publish a draft, even with an administrator role. A person with standing over every object in the draft publishes it on the console or with strazactl." }],
  ];
  it.each(refusals)("shows the refusal of %s as the server answered it", async (_name, status, body) => {
    const sentence = (body as { error: string }).error;
    vi.mocked(publishDraft).mockRejectedValue(new ApiError(sentence, status, false, 0, body));
    const { onPublished, onRefused } = mount({ ...VERDICT, risks: [REACH_RISK] });
    await userEvent.click(tickOf(REACH_RISK.sentence));
    await userEvent.click(publishButton());
    expect((await screen.findByRole("alert")).textContent).toBe(NOT_PUBLISHED + " " + sentence);
    expect(onPublished).not.toHaveBeenCalled();
    expect(onRefused).toHaveBeenCalledTimes(1);
    expect((onRefused.mock.calls[0][0] as ApiError).body).toEqual(body);
  });

  it("hands a 409's new verdict to the page, and asks again for a group that gained a line", async () => {
    const roles = ["desk-a", "desk-b"].map(wider);
    const next: DraftVerdict = { ...VERDICT, risks: [...roles, wider("desk-new")], risk_digest: "e".repeat(64) };
    const sentence = "Publish refused: desk-new will reach 2 more tickets on desk: T-1 and T-2. Confirm it, then publish again.";
    vi.mocked(publishDraft).mockRejectedValue(new ApiError(sentence, 409, false, 0, { error: sentence, verdict: next }));
    const { onVerdict, reverdict } = mount({ ...VERDICT, risks: roles });
    await userEvent.click(within(dialog()).getByRole("checkbox"));
    await userEvent.click(publishButton());
    await waitFor(() => expect(onVerdict).toHaveBeenCalledWith(next));
    reverdict(next);
    expect((within(dialog()).getByRole("checkbox") as HTMLInputElement).checked).toBe(false);
    expect(publishButton().disabled).toBe(true);
    expect((await screen.findByRole("alert")).textContent).toBe(NOT_PUBLISHED + " " + sentence);
  });

  // The three drafts of the fixture: the chips, each object or shared act
  // with the rows the Checks table draws for its lines, and the server's
  // sentence only where no row says the line, as of a policy turned off.
  const mocks: [string, typeof DRAFT_91, string[], unknown[]][] = [
    ["91", DRAFT_91, ["turned off", "1 policy", "demo-tools-readers", "1 holder", "operator", "2 holders"], [
      [null, ["demo-tools-readers-access", "turned off"], ["policy.guardrail-changed"]],
      ["Widens 2 roles", ["demo-tools-readers", "operator"], ["demo-tools/get-env", "demo-tools/get-sum", "demo-tools/get-env", "demo-tools/get-sum"]],
    ]],
    ["86", DRAFT_86, ["new", "1 role", "1 policy", "nobody has the role yet"], [[null, ["ux-walk-audio-access"], ["elevenlabs/" + ELEVENLABS_TOOLS.join(",")]]]],
    ["87", DRAFT_87, ["changed", "1 policy"], [[null, ["agent-guardrails", "applies to you"], ["deploy-ticket", "no-rm-rf"]]]],
  ];
  it.each(mocks)("draws the lines of draft %s as rows under the name of their object, and a sentence only where no row says it", (_id, d, wantChips, want) => {
    render(
      <TooltipProvider>
        <DraftPublish draft={d.draft} verdict={d.verdict} live={d.live} open onOpenChange={vi.fn()} onPublished={vi.fn()} />
      </TooltipProvider>,
    );
    expect(chips()).toEqual(wantChips);
    expect(others()).toEqual(want);
    for (const f of d.verdict.risks) expect([f.key, dialog().textContent?.includes(f.sentence)]).toEqual([f.key, f.key === "k91-guard"]);
  });

  it("draws a row's outcome now and after publishing with the gate's facts, and a covers line as the objects that join", () => {
    const { unmount } = render(
      <TooltipProvider>
        <DraftPublish draft={DRAFT_91.draft} verdict={DRAFT_91.verdict} live={DRAFT_91.live} open onOpenChange={vi.fn()} onPublished={vi.fn()} />
      </TooltipProvider>,
    );
    const env = document.querySelector('[data-block-fact="demo-tools/get-env"]') as HTMLElement;
    expect([...env.children].map((c) => c.textContent)).toEqual(["get-env", "on", "demo-tools", "needs approval", "the agent's sponsor", "ticket", "a day", "", "allowed"]);
    unmount();
    mount({ ...COVERS_DETAIL.verdict }, COVERS_DETAIL.draft);
    const covers = document.querySelector('[data-block-fact="tracker-triage/tracker"]') as HTMLElement;
    expect(covers.textContent).toContain("Tickets");
    expect([...covers.querySelectorAll("[data-added]")].map((e) => e.getAttribute("data-name"))).toEqual(["T-2", "T-3"]);
    expect(covers.querySelectorAll("[data-name]").length).toBe(2);
    expect(dialog().textContent).not.toContain(COVERS_DETAIL.verdict.risks[0].sentence);
  });

  // A draft about one server is titled by it, over an editor's title. Every
  // other draft keeps the editor's title, or the number of the draft.
  const NEW_GITHUB = DETAIL.draft.items[0];
  const titles: [string, Draft["items"], string | undefined, string, string[]][] = [
    ["adds a server from an editor", [NEW_GITHUB], "Publish this change to github?", "Publish github", ["new", "1 MCP server"]],
    ["adds a server on the draft page", [NEW_GITHUB], undefined, "Publish github", ["new", "1 MCP server"]],
    ["changes a server", [DETAIL.draft.items[1]], undefined, "Publish demo-tools", ["changed", "1 MCP server"]],
    ["adds a server and changes another", [NEW_GITHUB, DETAIL.draft.items[1]], "Publish this change to github?", "Publish this change to github?", ["new", "1 MCP server", "changed", "1 MCP server"]],
    ["removes a server", [DETAIL.draft.items[6]], undefined, "Publish draft 41", ["removed", "1 MCP server"]],
    ["changes a role alone", [DETAIL.draft.items[3]], undefined, "Publish draft 41", ["changed", "1 role"]],
    ["changes a policy alone", [DETAIL.draft.items[5]], undefined, "Publish draft 41", ["changed", "1 policy"]],
  ];
  it.each(titles)("titles a draft that %s and counts it in chips", (_name, items, title, want, wantChips) => {
    render(
      <TooltipProvider>
        <DraftPublish draft={{ ...DETAIL.draft, items }} verdict={{ ...VERDICT, risks: [], gains: [] }} open onOpenChange={vi.fn()} onPublished={vi.fn()} title={title} />
      </TooltipProvider>,
    );
    expect(within(dialog()).getByRole("heading").textContent).toBe(want);
    expect(chips()).toEqual(wantChips);
    expect(dialog().hasAttribute("aria-describedby")).toBe(true);
  });

  // The two lines of a new server about one host are one row and one field,
  // and the publish still sends the key of each.
  it("asks once for the two lines of one address and sends both keys", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    const credential = risk("k-cred", "server.credential-host", "App/github", { ack: "typed", typed: "api.githubcopilot.com", group: "server.credential-host", sentence: "Straza will send github's secret to api.githubcopilot.com, a host github has not used before." });
    const host = risk("k-new-host", "server.new-host", "App/github", { group: "server.new-host", sentence: "github will be reached at api.githubcopilot.com, a host no server uses today." });
    mount({ ...VERDICT, risks: [credential, host], gains: [] }, { ...DETAIL.draft, items: [NEW_GITHUB] });
    expect(document.querySelectorAll("[data-act]").length).toBe(1);
    expect(address("api.githubcopilot.com").querySelector("[data-goes]")?.textContent).toBe("Calls, with each person's token");
    expect(undo()).toBeNull();
    await userEvent.type(field("Type the address api.githubcopilot.com"), "api.githubcopilot.com");
    await userEvent.click(publishButton());
    expect(publishDraft).toHaveBeenCalledWith("41", { revision: 2, risk_digest: VERDICT.risk_digest, ticked: ["k-cred", "k-new-host"], typed: { "k-cred": "api.githubcopilot.com" } });
  });

  // Two kinds of line on one role stand under its name once, each with its
  // own tools row and its own control.
  it("puts two kinds of line of one role under its name once", () => {
    const gain = (tool: string, before: "needs-approval" | "not-reachable", after: "runs" | "needs-approval") => ({ role: "dev", server: "demo-tools", tool, holders_count: 2, before, after });
    const ungated = risk("k-ungated", "access.ungated", "Role/dev", { ack: "typed", typed: "dev", group: "access.ungated", rows: [{ server: "demo-tools", tool: "get-env" }] });
    const gated = risk("k-gated", "access.gated", "Role/dev", { group: "access.gated", rows: [{ server: "demo-tools", tool: "get-sum" }] });
    const dev = { kind: "Role" as const, name: "dev", op: "put" as const, doc: role("dev", "demo-tools", ["get-env", "get-sum"]), existed: true };
    mount({ ...VERDICT, risks: [ungated, gated], gains: [gain("get-env", "needs-approval", "runs"), gain("get-sum", "not-reachable", "needs-approval")] }, { ...DETAIL.draft, items: [dev] });
    expect(others()).toEqual([[null, ["dev"], ["demo-tools/get-env", "demo-tools/get-sum"]]]);
    expect(within(actWith("get-env")).getByRole("textbox")).toBe(field("Type dev to confirm"));
    expect(within(actWith("get-sum")).getByRole("checkbox")).toBe(tickOf("get-sum"));
    expect(dialog().textContent).not.toContain(ungated.sentence);
  });

  // Publishing the old version again only means something for an object
  // that exists today, so a draft that only adds objects leaves the line out.
  const undos: [string, typeof DRAFT_91, string | null][] = [
    ["adds a role and a policy", DRAFT_86, null],
    ["turns a policy off", DRAFT_91, "Publishing the old version again does not undo it."],
  ];
  it.each(undos)("says whether publishing the old version undoes a draft that %s", (_name, d, want) => {
    render(
      <TooltipProvider>
        <DraftPublish draft={d.draft} verdict={d.verdict} live={d.live} open onOpenChange={vi.fn()} onPublished={vi.fn()} />
      </TooltipProvider>,
    );
    expect(undo()).toBe(want);
  });

  it("names the proposer a changed policy applies to when someone else publishes it", () => {
    vi.mocked(snapshot).mockReturnValue({ user: "bob", roles: [], grants: "full", expiresIn: 300, sessionID: null });
    mount(DRAFT_87.verdict, DRAFT_87.draft);
    expect(document.querySelector("[data-applies]")?.textContent).toBe("applies to alice");
  });

  // What the dialog sends is the body publishBody built before the blocks
  // lost their sentences: each line's own key in the verdict's order, and
  // each typed line's own typed text, whatever the person typed for a
  // count. The expected bodies are written out by hand from the fixture.
  const bodies: [string, typeof DRAFT_91, () => Promise<void>, unknown][] = [
    ["91", DRAFT_91, async () => {
      await userEvent.type(field("Type demo-tools-readers-access to confirm"), "demo-tools-readers-access");
      await userEvent.type(field("Type 2 to confirm"), "2");
    }, { revision: 1, risk_digest: DRAFT_91.verdict.risk_digest, ticked: ["k91-guard", "k91-demo-tools-readers", "k91-operator"], typed: { "k91-guard": "demo-tools-readers-access", "k91-demo-tools-readers": "demo-tools-readers", "k91-operator": "operator" } }],
    ["86", DRAFT_86, async () => {
      await userEvent.click(within(dialog()).getByRole("checkbox"));
    }, { revision: 1, risk_digest: DRAFT_86.verdict.risk_digest, ticked: ["k86-local"], typed: {} }],
    ["87", DRAFT_87, async () => {
      await userEvent.type(field("Type agent-guardrails to confirm"), "Agent-Guardrails");
    }, { revision: 1, risk_digest: DRAFT_87.verdict.risk_digest, ticked: ["k87-guard"], typed: { "k87-guard": "agent-guardrails" } }],
  ];
  it.each(bodies)("sends the same publish body for draft %s, from a newer server and from an older one", async (_id, d, confirm, want) => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    for (const detail of [d, oldServer(d)]) {
      vi.mocked(publishDraft).mockClear();
      const { unmount } = render(
        <TooltipProvider>
          <DraftPublish draft={detail.draft} verdict={detail.verdict} live={detail.live} open onOpenChange={vi.fn()} onPublished={vi.fn()} />
        </TooltipProvider>,
      );
      await confirm();
      await userEvent.click(publishButton());
      expect(publishDraft).toHaveBeenCalledTimes(1);
      expect(publishDraft).toHaveBeenCalledWith(d.draft.id, want);
      unmount();
    }
  });

  it("takes an editor's title, lists the warnings, and leaves the toast to the editor when quiet", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    const onPublished = vi.fn();
    render(
      <TooltipProvider>
        <DraftPublish draft={DETAIL.draft} verdict={{ ...VERDICT, risks: [] }} open onOpenChange={vi.fn()} onPublished={onPublished} title="Publish this change to demo-tools?" warnings quiet />
      </TooltipProvider>,
    );
    expect(within(dialog()).getByRole("heading", { name: "Publish this change to demo-tools?" })).toBeTruthy();
    const warned = dialog().querySelector("[data-warnings]") as HTMLElement;
    expect([...warned.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Warnings", ...VERDICT.warnings.map((f) => f.sentence)]);
    expect(warned.querySelector("p")?.className).not.toContain("uppercase");
    await userEvent.click(publishButton());
    await waitFor(() => expect(onPublished).toHaveBeenCalledWith(PUBLISHED));
    expect(notify.ok).not.toHaveBeenCalled();
  });

  // A server's own secret and a role's secret saved for the other
  // credential type are two warnings with one code, one object and so one
  // key.
  it("lists two warnings with one key as two rows", () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const other = (sentence: string): DraftFinding => ({ code: "ready.secret-other-kind", class: "warning", object: "App/invoices", key: "k-other", sentence });
    const warnings = [other("The shared secret of invoices was saved for the other credential type."), other("The secret of billing on invoices was saved for the other credential type.")];
    render(
      <TooltipProvider>
        <DraftPublish draft={DETAIL.draft} verdict={{ ...VERDICT, risks: [], warnings }} open onOpenChange={vi.fn()} onPublished={vi.fn()} warnings />
      </TooltipProvider>,
    );
    const warned = dialog().querySelector("[data-warnings]") as HTMLElement;
    expect([...warned.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Warnings", ...warnings.map((f) => f.sentence)]);
    expect(errors.mock.calls.filter((c) => String(c[0]).includes("same key"))).toEqual([]);
    errors.mockRestore();
  });

  it("follows a warning that names its rules with its tags", () => {
    const warning: DraftFinding = { ...LOCAL_22, class: "warning", ack: undefined, group: undefined };
    render(
      <TooltipProvider>
        <DraftPublish draft={DRAFT_22.draft} verdict={{ ...DRAFT_22.verdict, risks: [], warnings: [warning] }} open onOpenChange={vi.fn()} onPublished={vi.fn()} warnings />
      </TooltipProvider>,
    );
    const warned = dialog().querySelector("[data-warnings]") as HTMLElement;
    expect([...warned.querySelectorAll("p")].map((p) => p.textContent)).toEqual(["Warnings", LOCAL_22.sentence + "codex-agent-discoverycodex-timecodex-gone"]);
    expect(ruleTags(warned)).toEqual([CODEX_CALLS[0], CODEX_CALLS[1], ["codex-gone", null]]);
  });

  it("keeps its own title, no warnings and its own toast by default", async () => {
    vi.mocked(publishDraft).mockResolvedValue(PUBLISHED);
    vi.mocked(notify.ok).mockClear();
    mount({ ...VERDICT, risks: [] });
    expect(dialog().querySelector("[data-warnings]")).toBeNull();
    expect(sign()).toBe("You sponsor joe-java-developer-agent, which proposed this draft.");
    await userEvent.click(publishButton());
    await waitFor(() => expect(notify.ok).toHaveBeenCalledWith("Draft 41 is live."));
  });
});
