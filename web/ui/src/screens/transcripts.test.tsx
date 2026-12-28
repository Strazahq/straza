import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Transcripts } from "./transcripts";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ApiError, captureConfig } from "@/lib/api";
import { type ConversationUser, type ReaderProps, listFilterValues, listRecorded, listRecordedGroups, listRecordedUsers } from "@/lib/conversations";
import { navigate, pathFor, useRouter } from "@/lib/router";
import { type Row, company, recorded } from "@/test/recorded-fixture";

// The browser hash is stubbed, so a test can hunt an exact value under
// jsdom, which has no secure context, and can take the hash away again.
const chain = vi.hoisted(() => ({ secure: true, hex: "9f2c1d" + "0a".repeat(29) }));
vi.mock("@/lib/chain", () => ({ get canHash() { return chain.secure; }, sha256Hex: vi.fn(async () => chain.hex) }));

const seat = vi.hoisted(() => ({ areas: null as Record<string, true> | null }));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), adminAreas: () => seat.areas }));
vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), captureConfig: vi.fn() }));
vi.mock("@/lib/conversations", () => ({ listRecorded: vi.fn(), listRecordedUsers: vi.fn(), listRecordedGroups: vi.fn(), listFilterValues: vi.fn() }));

// The reader has a suite of its own. The stand-in shows what the frame
// hands it, and works its three doors.
const reader = vi.hoisted(() => ({ props: null as ReaderProps | null, mounts: 0 }));
vi.mock("@/components/transcripts/reader", async () => {
  const React = await import("react");
  return {
    Reader: (props: ReaderProps) => {
      reader.props = props;
      React.useEffect(() => { reader.mounts++; }, []);
      return <div data-reader={props.id}><button onClick={props.list.onBack}>way back</button></div>;
    },
  };
});

const ON = { capture: { policy_sets: 1, mode: "redact", retention_hours: 720, body_store: "inline" } };
const SECRET = "not-a-real-secret-value";

function Page() {
  const { location } = useRouter();
  return <main>{location.kind === "route" && location.key === "transcripts" ? <Transcripts rest={location.rest} /> : <h1 tabIndex={-1}>{location.kind === "route" ? location.key : "not found"}</h1>}</main>;
}

const serve = (rows: Row[]) => {
  const r = recorded(rows);
  vi.mocked(listRecorded).mockReset().mockImplementation(r.listRecorded as never);
  vi.mocked(listRecordedUsers).mockReset().mockImplementation(r.listRecordedUsers as never);
  vi.mocked(listRecordedGroups).mockReset().mockImplementation(r.listRecordedGroups);
  vi.mocked(listFilterValues).mockReset().mockImplementation(r.listFilterValues);
};
const mount = async (rest: string[] = []) => {
  window.history.pushState(null, "", pathFor("transcripts", rest));
  render(<TooltipProvider><Page /></TooltipProvider>);
  await act(async () => undefined);
};

const rows = () => [...document.querySelectorAll<HTMLElement>("tr[data-row]")];
const row = (id: string) => rows().find((r) => r.dataset.row === id) as HTMLElement;
const names = () => rows().map((r) => r.getAttribute("aria-label"));
const heads = () => [...document.querySelectorAll("th")].map((h) => h.textContent);
const list = () => document.querySelector("[data-list]") as HTMLElement;
const count = () => document.querySelector("[data-count]")?.textContent;
const segment = (had: string) => document.querySelector("[data-had=" + had + "]") as HTMLElement;
const tags = () => [...document.querySelectorAll("[data-tag]")].map((t) => t.textContent);
const tab = (name: RegExp) => screen.getByRole("tab", { name });
const field = () => document.querySelector("[data-list-search]") as HTMLInputElement;
const here = () => window.location.pathname;
const lastUsers = () => vi.mocked(listRecordedUsers).mock.lastCall?.[0];
const lastTalks = () => vi.mocked(listRecorded).mock.lastCall?.[0];
const calls = () => [listRecorded, listRecordedUsers, listRecordedGroups, listFilterValues].reduce((n, f) => n + vi.mocked(f).mock.calls.length, 0);
const settled = () => waitFor(() => expect(document.querySelector("[aria-busy=true]")).toBeNull());
const pick = async (button: string | RegExp, item: string | RegExp) => {
  await userEvent.click(screen.getByRole("button", { name: button }));
  await userEvent.click(await screen.findByRole(/^(No groups|Sponsor|Swarm|Today|Last|All days)/.test(String(item)) ? "menuitemradio" : "menuitem", { name: item }));
};
// gate holds one answer back until it is let go.
const gate = <T,>() => { let open!: (v: T) => void; const wait = new Promise<T>((r) => { open = r; }); return { wait, open }; };

beforeEach(() => {
  seat.areas = null;
  chain.secure = true;
  reader.props = null;
  reader.mounts = 0;
  window.localStorage.clear();
  window.matchMedia = ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} })) as never;
  serve(company());
  vi.mocked(captureConfig).mockReset().mockResolvedValue(ON);
});

describe("the start of Transcripts", () => {
  it("lists the agents and people with the most denied calls first, and the numbers of both tabs from one read", async () => {
    await mount();
    expect(calls()).toBe(1);
    expect(lastUsers()).toMatchObject({ sort: "denied", order: "desc", limit: 50 });
    expect(Date.now() - Date.parse(lastUsers()?.since || "")).toBeGreaterThanOrEqual(7 * 86400000);
    expect(heads()).toEqual(["Name", "Sponsor", "Machine", "Latest conversation", "Conversations", "Denied", "Needed approval", "Last active"]);
    expect(document.querySelector("th[aria-sort]")?.textContent).toBe("Denied");
    expect(tab(/^Agents and people/).textContent).toBe("Agents and people 120");
    expect(tab(/^Conversations/).textContent).toBe("Conversations 300");
    expect(count()).toBe("50 of 120 agents and people");
    expect([segment("all"), segment("live"), segment("denied"), segment("approval")].map((s) => s.textContent)).toEqual(["All", "Live now 6", "Denied 20", "Needed approval 14"]);
    expect(await screen.findByText("Recording on")).toBeTruthy();
    // Zero is muted, and only the numbers that need a look have a colour.
    const cells = [...rows()[0].querySelectorAll("td")];
    expect(cells[5].querySelector("button")?.className).toContain("text-danger");
    expect(row("u-6").querySelector("[data-column=approvals] span")?.className).toContain("text-muted-foreground");
    // The table is fixed, and every column but one has a width.
    expect([...document.querySelectorAll("col")].filter((c) => !(c as HTMLElement).style.width)).toHaveLength(1);
  });

  it("says how many more machines a user ran on", async () => {
    await mount();
    const more = row("u-6").querySelector("[data-more-machines]") as HTMLElement;
    expect(more.textContent).toBe("+2");
    await userEvent.hover(more);
    expect((await screen.findAllByText("2 more machines in these days")).length).toBeGreaterThan(0);
  });

  it("drops the sponsor and the harness in a narrow window", async () => {
    window.matchMedia = ((q: string) => ({ matches: q.includes("max-width"), media: q, addEventListener() {}, removeEventListener() {} })) as never;
    await mount();
    expect(heads()).toEqual(["Name", "Machine", "Latest conversation", "Conversations", "Denied", "Needed approval", "Last active"]);
    await userEvent.click(tab(/^Conversations/));
    await waitFor(() => expect(heads()).toEqual(["First question", "Who", "Machine", "Folder", "Result", "Last activity"]));
  });

  it("loads 50 more under the same start of the days, and Reload reads the first page again with the filter and the sort", async () => {
    await mount();
    await userEvent.click(segment("denied"));
    await userEvent.click(screen.getByRole("button", { name: "Name" }));
    await settled();
    await userEvent.click(segment("all"));
    await waitFor(() => expect(count()).toBe("50 of 120 agents and people"));
    const first = lastUsers();
    await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
    await waitFor(() => expect(count()).toBe("100 of 120 agents and people"));
    expect(lastUsers()).toEqual({ ...first, cursor: "50" });
    await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
    await waitFor(() => expect(count()).toBe("120 agents and people"));
    expect(screen.queryByRole("button", { name: "Load 50 more" })).toBeNull();
    expect(new Set(rows().map((r) => r.dataset.row)).size).toBe(120);
    await userEvent.click(screen.getByRole("button", { name: "Reload" }));
    await waitFor(() => expect(count()).toBe("50 of 120 agents and people"));
    expect(lastUsers()).toMatchObject({ sort: "name", order: "asc" });
  });

  it("reads the numbers of the tabs once beside a list that does not know them", async () => {
    await mount();
    await userEvent.click(tab(/^Conversations/));
    await screen.findByText("Question 0.0");
    expect(listRecordedUsers).toHaveBeenCalledTimes(1);
    await pick("Last 7 days", "Today");
    await waitFor(() => expect(listRecordedUsers).toHaveBeenCalledTimes(2));
    expect(lastUsers()).toMatchObject({ limit: 1 });
    expect(lastUsers()?.had).toBeUndefined();
    expect(new Date(lastTalks()?.since || "").toISOString().slice(10)).toBe("T00:00:00.000Z");
  });
});

describe("the steps and the way back", () => {
  it("opens a user from the row, a conversation from there, and goes back to the same rows at the same place", async () => {
    await mount();
    await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
    await waitFor(() => expect(rows()).toHaveLength(100));
    fireEvent.scroll(list(), { target: { scrollTop: 700 } });
    const u = rows()[60];
    const id = u.dataset.row as string;
    act(() => u.focus());
    await userEvent.keyboard("{Enter}");
    expect(here()).toBe(pathFor("transcripts", ["user", id]));
    expect(await screen.findByRole("heading", { level: 2, name: u.getAttribute("aria-label") as string })).toBeTruthy();
    await waitFor(() => expect(heads()).toEqual(["First question", "Machine", "Folder", "Actions", "Result", "Last activity"]));
    // The row knew who the user is, so nothing asks for it again.
    expect(listRecordedUsers).toHaveBeenCalledTimes(2);
    const c = rows()[0].dataset.row as string;
    await userEvent.click(rows()[0]);
    expect(here()).toBe(pathFor("transcripts", [c]));
    expect(reader.props).toMatchObject({ id: c, search: "", hit: null, list: { title: u.getAttribute("aria-label"), more: false } });
    const before = calls();

    act(() => window.history.back());
    await waitFor(() => expect(here()).toBe(pathFor("transcripts", ["user", id])));
    await waitFor(() => expect(document.activeElement).toBe(row(c)));
    act(() => window.history.back());
    await waitFor(() => expect(here()).toBe(pathFor("transcripts")));
    await waitFor(() => expect(document.activeElement).toBe(row(id)));
    expect(rows()).toHaveLength(100);
    expect(list().scrollTop).toBe(700);
    expect(calls()).toBe(before);
  });

  it("goes back in the history from the reader and from the user's page, so the browser's Back does not return to them", async () => {
    await mount();
    const steps = window.history.length;
    await userEvent.click(rows()[3]);
    await waitFor(() => expect(heads()[0]).toBe("First question"));
    await userEvent.click(rows()[0]);
    expect(window.history.length).toBe(steps + 2);
    // Another conversation in the reader takes the place of the first one.
    act(() => reader.props?.list.onOpen(reader.props.list.rows[1] || reader.props.list.rows[0]));
    expect(window.history.length).toBe(steps + 2);
    await userEvent.click(screen.getByRole("button", { name: "way back" }));
    await waitFor(() => expect(here()).toMatch(/\/user\//));
    // The address changes before the page of the user is drawn.
    await userEvent.click(await screen.findByRole("button", { name: "Agents and people" }));
    await waitFor(() => expect(here()).toBe(pathFor("transcripts")));
    expect(window.history.length).toBe(steps + 2);
  });

  it.each([["denied", "2 denied", "u-0"], ["approval", "1 needed approval", "u-0"]])("opens the user with %s set from its number", async (had, label, id) => {
    await mount();
    await userEvent.click(within(row(id)).getByRole("button", { name: label }));
    expect(here()).toBe(pathFor("transcripts", ["user", id]));
    expect(segment(had).getAttribute("aria-pressed")).toBe("true");
    await waitFor(() => expect(lastTalks()).toMatchObject({ user: id, had }));
  });

  it("keeps the search, the tab and the filter while the reader is open, and opens it at the hit", async () => {
    await mount();
    await userEvent.click(tab(/^Conversations/));
    await userEvent.type(field(), "BANK details{Enter}");
    await waitFor(() => expect(count()).toBe("24 conversations"));
    expect(lastTalks()).toMatchObject({ q: "BANK details" });
    expect(lastTalks()?.order).toBeUndefined();
    const r = row("c-10-1");
    expect(r.querySelector("[data-hit]")?.textContent).toBe("The answer 10.1 names the bank details.");
    expect(r.querySelector("mark")?.textContent).toBe("bank details");
    // A search has one order, so its head is no control.
    expect(screen.queryByRole("button", { name: "Last activity" })).toBeNull();
    await userEvent.click(r);
    expect(reader.props).toMatchObject({ id: "c-10-1", search: "BANK details", hit: { turn: "t-c-10-1" }, list: { title: "All conversations", tags: ["“BANK details”"], total: null } });
    act(() => reader.props?.list.onBack());
    await waitFor(() => expect(document.activeElement).toBe(row("c-10-1")));
    expect(field().value).toBe("BANK details");
    expect(tab(/^Conversations/).getAttribute("aria-selected")).toBe("true");
  });

  it("stands a conversation that was opened by its address beside all conversations", async () => {
    await mount(["c-10-1"]);
    await waitFor(() => expect(reader.props?.list.total).toBe(300));
    expect(reader.props).toMatchObject({ id: "c-10-1", list: { title: "All conversations", tags: [], more: true } });
    act(() => reader.props?.list.onMore());
    await waitFor(() => expect(reader.props?.list.rows).toHaveLength(100));
    act(() => reader.props?.list.onBack());
    await waitFor(() => expect(rows()).toHaveLength(100));
    expect(here()).toBe(pathFor("transcripts"));
    expect(tab(/^Conversations/).getAttribute("aria-selected")).toBe("true");
  });

  it("asks who the user of an address is", async () => {
    await mount(["user", "u-1"]);
    expect(await screen.findByRole("heading", { level: 2, name: "bot-001" })).toBeTruthy();
    expect(document.querySelector("[data-who-line]")?.textContent).toBe("Agent, sponsor joe·swarm claims");
    expect(listRecordedUsers).toHaveBeenCalledWith({ user: "u-1", limit: 1 });
    await userEvent.click(screen.getByRole("button", { name: "Open user" }));
    expect(here()).toBe(pathFor("users", ["u-1"]));
  });

  // The entry before such an address is another page, such as the session's,
  // so the way back must not go back in the history.
  it("goes to the lists, and not out of Transcripts, after a row was opened beside such a conversation", async () => {
    window.history.pushState(null, "", pathFor("sessions", ["s-1"]));
    await mount(["c-10-1"]);
    await waitFor(() => expect(reader.props?.list.rows).toHaveLength(50));
    act(() => reader.props?.list.onOpen(reader.props.list.rows[4]));
    const next = reader.props?.id;
    expect(next).not.toBe("c-10-1");
    await userEvent.click(screen.getByRole("button", { name: "way back" }));
    await waitFor(() => expect(here()).toBe(pathFor("transcripts")));
    await waitFor(() => expect(document.activeElement).toBe(row(next as string)));
  });

  // A refresh of the browser keeps the entry of the history, and nothing else.
  it("knows after a refresh whose list the reader stands beside", async () => {
    window.history.pushState(null, "", pathFor("transcripts", ["c-0-0"]));
    window.history.replaceState({ transcriptsFrom: "u-1" }, "");
    render(<TooltipProvider><Page /></TooltipProvider>);
    await waitFor(() => expect(reader.props?.list).toMatchObject({ title: "bot-001", total: 2 }));
    expect(lastTalks()).toMatchObject({ user: "u-1" });
  });

  it("names a user that nothing is known about by the id", async () => {
    await mount(["user", "0199aa00-1111-2222"]);
    expect(await screen.findByRole("heading", { level: 2, name: "0199aa00" })).toBeTruthy();
    expect(await screen.findByText("No conversation matches these filters.")).toBeTruthy();
  });

  // Every object of JavaScript has these names, so a table that is read by
  // the address answers something for each.
  it.each(["__proto__", "constructor", "toString"])("says the id of a user called %s and shows a list", async (id) => {
    await mount(["user", id]);
    expect(await screen.findByRole("heading", { level: 2, name: id.slice(0, 8) })).toBeTruthy();
    expect(vi.mocked(listRecorded)).toHaveBeenCalledWith(expect.objectContaining({ user: id }));
  });

  it("reads a user again when the row is opened again", async () => {
    await mount();
    await userEvent.click(row("u-0"));
    await waitFor(() => expect(listRecorded).toHaveBeenCalledTimes(1));
    act(() => window.history.back());
    await waitFor(() => expect(row("u-0")).toBeTruthy());
    await userEvent.click(row("u-0"));
    await waitFor(() => expect(listRecorded).toHaveBeenCalledTimes(2));
  });

  it("reads the reader again on Reload", async () => {
    await mount(["c-10-1"]);
    await userEvent.click(screen.getByRole("button", { name: "Reload" }));
    await waitFor(() => expect(reader.mounts).toBe(2));
  });
});

describe("the groups", () => {
  it.each(["Sponsor", "Swarm"])("open exactly the users they count, by %s", async (by) => {
    await mount();
    await pick("Group by", by);
    await waitFor(() => expect(heads()).toEqual([by, "Count", "Live now", "Conversations", "Denied", "Needed approval"]));
    expect(screen.getByRole("button", { name: "Grouped by " + by.toLowerCase() })).toBeTruthy();
    expect(document.querySelector("[data-had]")).toBeNull();
    const groups = rows().map((r) => [r.dataset.row as string, r.querySelector("[data-column=users]")?.textContent as string]);
    expect(groups.reduce((n, [, c]) => n + Number(c), 0)).toBe(120);
    expect(groups.some(([key]) => key === " service")).toBe(true);
    for (const [key, users] of groups) {
      await userEvent.click(row(key));
      await waitFor(() => expect(heads()[0]).toBe("Name"));
      await waitFor(() => expect(count()?.replace(/^.* of /, "").split(" ")[0]).toBe(users));
      await pick("Group by", by);
      await waitFor(() => expect(heads()[0]).toBe(by));
      if (tags().length) await userEvent.click(screen.getByRole("button", { name: "Clear all" }));
      await waitFor(() => expect(rows()).toHaveLength(groups.length));
    }
  });

  it("open with the segment of the number that was clicked, and sort by a head", async () => {
    await mount();
    await pick("Group by", "Sponsor");
    await waitFor(() => expect(heads()[0]).toBe("Sponsor"));
    await userEvent.click(screen.getByRole("button", { name: "Sponsor" }));
    expect(names()).toEqual([...names()].sort((a, b) => String(a).localeCompare(String(b))));
    await userEvent.click(within(row("carol")).getByRole("button", { name: / denied$/ }));
    await waitFor(() => expect(listRecordedUsers).toHaveBeenCalledWith(expect.objectContaining({ sponsor: "carol", had: "denied", limit: 50 })));
    expect(tags()).toEqual(["Sponsorcarol"]);
  });
});

describe("the search of a name", () => {
  it("finds names, says that nobody has one, and hands the text to the conversations", async () => {
    await mount();
    await userEvent.type(field(), "bot-01");
    await waitFor(() => expect(count()).toBe("9 agents and people"));
    expect(lastUsers()).toMatchObject({ name: "bot-01" });
    // The numbers of the tabs stay those of the filters.
    expect(tab(/^Agents and people/).textContent).toBe("Agents and people 120");
    await userEvent.clear(field());
    await userEvent.type(field(), "bank details");
    expect(await screen.findByText("Nobody in these days and filters has this name.")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Search the conversations for “bank details”" }));
    await waitFor(() => expect(count()).toBe("24 conversations"));
    expect(field().value).toBe("bank details");
    expect(document.activeElement).toBe(field());
  });

  it("asks once after the last key", async () => {
    await mount();
    await userEvent.type(field(), "bot");
    await waitFor(() => expect(lastUsers()?.name).toBe("bot"));
    expect(listRecordedUsers).toHaveBeenCalledTimes(2);
  });

  it("keeps a filter that was set while the text was still typed", async () => {
    await mount();
    fireEvent.change(field(), { target: { value: "bot" } });
    fireEvent.click(segment("denied"));
    await waitFor(() => expect(lastUsers()).toMatchObject({ name: "bot", had: "denied" }));
  });
});

describe("the search of the texts", () => {
  it("asks on its own a moment after the last key, and says so while it reads", async () => {
    await mount();
    await userEvent.click(tab(/^Conversations/));
    await screen.findByText("Question 0.0");
    const g = gate<Awaited<ReturnType<typeof listRecorded>>>();
    vi.mocked(listRecorded).mockImplementationOnce(() => g.wait);
    await userEvent.type(field(), "bank");
    expect(listRecorded).toHaveBeenCalledTimes(1);
    expect(await screen.findByText("Searching the recorded turns.")).toBeTruthy();
    expect(rows().length).toBe(50);
    await act(async () => g.open({ items: [], next_cursor: "" }));
    expect(await screen.findByText("No conversation in these days and filters holds this text.")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(rows().length).toBe(50));
    expect(document.activeElement).toBe(field());
  });

  // A search answers after some seconds with what it found so far, so a page
  // can hold no row and still name a next one.
  describe("goes on by itself over pages without a row", () => {
    type Page = Awaited<ReturnType<typeof listRecorded>>;
    const EMPTY_PAGE = (next: string): Page => ({ items: [], next_cursor: next });
    const found = (id: string, next = ""): Page => ({ items: [{ id, user_id: "u-1", username: "bot-001", question: "Found " + id, first_at: "2026-12-20T10:00:00Z", last_at: "2026-12-20T10:00:00Z" }], next_cursor: next });
    const SEARCHING = "Searching the recorded turns.";
    const NO_TEXT = "No conversation in these days and filters holds this text.";
    // held answers each search by a gate of its own, in the order they come.
    const held = () => {
      const pages = Array.from({ length: 6 }, () => gate<Page>());
      const plain = vi.mocked(listRecorded).getMockImplementation();
      let n = 0;
      vi.mocked(listRecorded).mockImplementation((f) => (f.q ? pages[n++].wait : (plain as typeof listRecorded)(f)));
      return pages;
    };
    const asked = () => vi.mocked(listRecorded).mock.calls.map(([f]) => f).filter((f) => f.q).map((f) => [f.q, f.cursor || ""]);
    const search = async (text: string) => {
      await userEvent.clear(field());
      await userEvent.type(field(), text + "{Enter}");
    };
    const start = async () => {
      await mount();
      await userEvent.click(tab(/^Conversations/));
      await screen.findByText("Question 0.0");
    };

    it("until a row comes", async () => {
      await start();
      const pages = held();
      await search("rare");
      await act(async () => pages[0].open(EMPTY_PAGE("a")));
      expect(screen.getByText(SEARCHING)).toBeTruthy();
      expect(screen.queryByText(NO_TEXT)).toBeNull();
      await act(async () => pages[1].open(EMPTY_PAGE("b")));
      expect(screen.getByText(SEARCHING)).toBeTruthy();
      await act(async () => pages[2].open(found("x-1", "c")));
      expect(names()).toEqual(["Found x-1"]);
      expect(screen.queryByText(SEARCHING)).toBeNull();
      // It stops at the first row and leaves the rest to the person.
      expect(asked()).toEqual([["rare", ""], ["rare", "a"], ["rare", "b"]]);
      const since = vi.mocked(listRecorded).mock.calls.filter(([f]) => f.q).map(([f]) => f.since);
      expect(new Set(since).size).toBe(1);

      // Load 50 more goes on the same way, also over a row that is there.
      await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
      await act(async () => pages[3].open(EMPTY_PAGE("d")));
      expect(screen.getByText(SEARCHING)).toBeTruthy();
      expect(names()).toEqual(["Found x-1"]);
      await act(async () => pages[4].open(found("x-1", "e")));
      expect(screen.getByText(SEARCHING)).toBeTruthy();
      await act(async () => pages[5].open(found("x-2")));
      expect(names()).toEqual(["Found x-1", "Found x-2"]);
      expect(asked().slice(3)).toEqual([["rare", "c"], ["rare", "d"], ["rare", "e"]]);
      expect(screen.queryByText(SEARCHING)).toBeNull();
      expect(screen.queryByRole("button", { name: "Load 50 more" })).toBeNull();
    });

    it("until there is no cursor, and says only then that nothing holds the text", async () => {
      await start();
      const pages = held();
      await search("rare");
      for (const [i, next] of ["a", "b"].entries()) {
        await act(async () => pages[i].open(EMPTY_PAGE(next)));
        expect(screen.queryByText(NO_TEXT)).toBeNull();
        expect(screen.getByText(SEARCHING)).toBeTruthy();
      }
      await act(async () => pages[2].open(EMPTY_PAGE("")));
      expect(screen.getByText(NO_TEXT)).toBeTruthy();
      expect(screen.queryByText(SEARCHING)).toBeNull();
      expect(asked()).toHaveLength(3);
    });

    it("until another question is asked, after which the old one asks nothing more", async () => {
      await start();
      const pages = held();
      await search("rare");
      await act(async () => pages[0].open(EMPTY_PAGE("a")));
      await search("other");
      await act(async () => pages[1].open(EMPTY_PAGE("b")));
      expect(asked()).toEqual([["rare", ""], ["rare", "a"], ["other", ""]]);
      await act(async () => pages[2].open(found("x-9")));
      expect(names()).toEqual(["Found x-9"]);
      expect(asked()).toHaveLength(3);
    });

    it.each([
      ["another tab", async () => { await userEvent.click(tab(/^Agents and people/)); }],
      ["another screen", async () => { act(() => navigate("sessions")); await waitFor(() => expect(screen.queryByRole("tab")).toBeNull()); }],
    ])("until %s is opened, since nobody looks at it there", async (_name, leave) => {
      await start();
      const pages = held();
      await search("rare");
      await act(async () => pages[0].open(EMPTY_PAGE("a")));
      await leave();
      await act(async () => pages[1].open(EMPTY_PAGE("b")));
      expect(asked()).toEqual([["rare", ""], ["rare", "a"]]);
    });

    it("and starts again when the list it was left on is shown again", async () => {
      await mount();
      await userEvent.click(row("u-1"));
      await screen.findByText("Question 1.0");
      const pages = held();
      await search("rare");
      await act(async () => pages[0].open(EMPTY_PAGE("a")));
      act(() => window.history.back());
      await waitFor(() => expect(heads()[0]).toBe("Name"));
      await act(async () => pages[1].open(EMPTY_PAGE("b")));
      expect(asked()).toHaveLength(2);
      act(() => window.history.forward());
      await waitFor(() => expect(asked()).toHaveLength(3));
      expect(asked()[2]).toEqual(["rare", ""]);
      await act(async () => pages[2].open(found("x-1")));
      await waitFor(() => expect(names()).toEqual(["Found x-1"]));
    });

    it("and goes on from where it was when a page of Load 50 more failed", async () => {
      await start();
      const pages = held();
      await search("rare");
      await act(async () => pages[0].open(found("x-1", "a")));
      vi.mocked(listRecorded).mockResolvedValueOnce(EMPTY_PAGE("b")).mockRejectedValueOnce(Object.assign(new Error("bad gateway"), { status: 502 }));
      await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
      expect(await screen.findByText(/bad gateway/)).toBeTruthy();
      expect(names()).toEqual(["Found x-1"]);
      await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
      expect(asked()[asked().length - 1]).toEqual(["rare", "b"]);
      await act(async () => pages[1].open(found("x-2")));
      expect(names()).toEqual(["Found x-1", "Found x-2"]);
    });
  });

  it("is off while the texts are stored in S3, and offers no way into it", async () => {
    vi.mocked(captureConfig).mockResolvedValue({ capture: { ...ON.capture, body_store: "s3" } });
    await mount();
    expect(field().disabled).toBe(false);
    await userEvent.type(field(), "nobody-here");
    expect(await screen.findByText("Nobody in these days and filters has this name.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Search the conversations/ })).toBeNull();
    await userEvent.click(tab(/^Conversations/));
    expect(field().disabled).toBe(true);
    expect(field().placeholder).toBe("The text is stored in S3. Use Find an exact value under More.");
  });

  it("finds an exact value by its hash, and the value is in no request", async () => {
    await mount();
    await pick("More", "Find an exact value");
    const box = await screen.findByRole("textbox", { name: "Value" });
    expect(screen.getByText("Your browser hashes the value. Only the hash is sent.")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Search" }));
    expect(screen.getByText("Type what to search for.")).toBeTruthy();
    expect(document.activeElement).toBe(box);
    await userEvent.type(box, SECRET);
    await userEvent.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() => expect(lastTalks()).toMatchObject({ hash: "sha256:" + chain.hex }));
    expect(lastTalks()?.q).toBeUndefined();
    await waitFor(() => expect(names()).toEqual(["Question 10.0"]));
    expect(tags()).toEqual(["Exact value9f2c1d0a0a0a…"]);
    for (const f of [listRecorded, listRecordedUsers, listRecordedGroups, listFilterValues]) expect(JSON.stringify(vi.mocked(f).mock.calls)).not.toContain(SECRET);
    expect(document.body.innerHTML).not.toContain(SECRET);
    expect(here()).not.toContain(SECRET);
    await userEvent.click(screen.getByRole("button", { name: "Clear Exact value" }));
    await waitFor(() => expect(rows().length).toBe(50));
  });

  it("says why it cannot hash on a page without HTTPS", async () => {
    chain.secure = false;
    await mount();
    await pick("More", "Find an exact value");
    expect(await screen.findByText("Exact value needs HTTPS or localhost. Open the console over HTTPS.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Search" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("opens a session by its id", async () => {
    await mount();
    await pick("More", "Open a session by its id");
    const box = await screen.findByRole("textbox", { name: "Session id" });
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    expect(screen.getByText("Type the id of a session.")).toBeTruthy();
    await userEvent.type(box, "  0199cf12-4b1e {Enter}");
    expect(here()).toBe(pathFor("transcripts", ["0199cf12-4b1e"]));
    expect(reader.props?.id).toBe("0199cf12-4b1e");
    await userEvent.click(screen.getByRole("button", { name: "way back" }));
    await waitFor(() => expect(here()).toBe(pathFor("transcripts")));
  });
});

describe("the answers", () => {
  it("drops the answer of an older question that comes late", async () => {
    await mount();
    const old = gate<Awaited<ReturnType<typeof listRecordedUsers>>>();
    vi.mocked(listRecordedUsers).mockImplementationOnce(() => old.wait);
    await userEvent.click(segment("denied"));
    await userEvent.click(segment("live"));
    await waitFor(() => expect(rows()).toHaveLength(6));
    const live = names();
    await act(async () => old.open({ items: [{ user_id: "late", conversations: 1, last_at: "2026-12-01T00:00:00Z" } as ConversationUser], next_cursor: "", counts: { all: 1, live: 0 } }));
    expect(names()).toEqual(live);
  });

  // The same reader has one record of the same request in ten minutes, so a
  // view that is loaded again must send what it sent before.
  it("asks the same question again when each list is loaded five minutes later", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-22T14:31:07.123Z") });
    const walk = async () => {
      serve(company());
      const { unmount } = render(<TooltipProvider><Page /></TooltipProvider>);
      await settled();
      await userEvent.click(tab(/^Conversations/));
      await settled();
      await userEvent.type(field(), "rare{Enter}");
      await settled();
      await userEvent.click(tab(/^Agents and people/));
      await pick("Group by", "Sponsor");
      await settled();
      await userEvent.click(screen.getByRole("button", { name: "Reload" }));
      await settled();
      unmount();
      return [listRecordedUsers, listRecorded, listRecordedGroups].map((f) => vi.mocked(f).mock.calls.map((c) => JSON.stringify(c)));
    };
    try {
      window.history.pushState(null, "", pathFor("transcripts", []));
      const first = await walk();
      expect(first.map((c) => c.length > 0)).toEqual([true, true, true]);
      expect(first[1].some((c) => c.includes('"q":"rare"'))).toBe(true);
      vi.setSystemTime(new Date("2026-12-22T14:36:07.123Z"));
      expect(await walk()).toEqual(first);
    } finally {
      vi.useRealTimers();
    }
  });

  // Every filter is part of a cursor, since included, so strazad refuses a
  // second page, and counts another set, when since moves by a second.
  it("works out since once for a list and sends the same text with its pages, its counts and its values", async () => {
    vi.useFakeTimers({ toFake: ["Date"], now: new Date("2026-12-22T14:31:00.123Z") });
    try {
      await mount();
      const first = "2026-12-15T14:30:00.000Z";
      expect(lastUsers()?.since).toBe(first);
      vi.setSystemTime(new Date("2026-12-22T14:40:00Z"));
      await userEvent.click(screen.getByRole("button", { name: "Load 50 more" }));
      await waitFor(() => expect(rows()).toHaveLength(100));
      expect(lastUsers()).toMatchObject({ since: first, cursor: "50" });
      await userEvent.click(screen.getByRole("button", { name: "Filter" }));
      await waitFor(() => expect(listFilterValues).toHaveBeenCalled());
      expect(vi.mocked(listFilterValues).mock.lastCall?.[2].since).toBe(first);
      await userEvent.keyboard("{Escape}");

      // Another filter is a new start, for the list and for the tabs' numbers.
      vi.setSystemTime(new Date("2026-12-22T14:50:00Z"));
      await userEvent.click(tab(/^Conversations/));
      await waitFor(() => expect(lastTalks()?.since).toBe("2026-12-15T14:50:00.000Z"));
      vi.setSystemTime(new Date("2026-12-22T14:55:00Z"));
      await pick("Last 7 days", "All days");
      await waitFor(() => expect(lastUsers()).toMatchObject({ since: "", limit: 1 }));
      expect(lastTalks()?.since).toBe("");
      await pick("All days", "Last 30 days");
      await waitFor(() => expect(lastUsers()).toMatchObject({ since: "2026-11-22T14:50:00.000Z", limit: 1 }));
      expect(lastTalks()?.since).toBe("2026-11-22T14:50:00.000Z");

      vi.setSystemTime(new Date("2026-12-22T15:00:00Z"));
      await userEvent.click(screen.getByRole("button", { name: "Reload" }));
      await waitFor(() => expect(lastUsers()).toMatchObject({ since: "2026-11-22T15:00:00.000Z", limit: 1 }));
      expect(lastTalks()?.since).toBe("2026-11-22T15:00:00.000Z");
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows the sentence of strazad when the searched text is too long, and cuts nothing on its own", async () => {
    await mount();
    await userEvent.click(tab(/^Conversations/));
    await screen.findByText("Question 0.0");
    const long = "a".repeat(300);
    vi.mocked(listRecorded).mockRejectedValueOnce(Object.assign(new Error("q was not applied: it is 300 bytes long, and a search takes at most 256. Send a shorter part of the text."), { status: 400 }));
    act(() => field().focus());
    await userEvent.paste(long);
    await userEvent.keyboard("{Enter}");
    const block = await screen.findByText(/q was not applied/);
    expect(lastTalks()).toMatchObject({ q: long });
    expect(block.textContent).toContain("The recorded conversations could not be read: q was not applied: it is 300 bytes long, and a search takes at most 256. Send a shorter part of the text. Reload to try again.");
    expect(rows()).toHaveLength(50);
    expect(document.querySelector("[aria-busy=true]")).toBeNull();
  });

  it("keeps the rows through a failed read and says what failed", async () => {
    await mount();
    vi.mocked(listRecordedUsers).mockRejectedValueOnce(Object.assign(new Error("unreachable"), { status: 0, unreachable: true }));
    await userEvent.click(screen.getByRole("button", { name: "Reload" }));
    const block = await screen.findByRole("status");
    expect(block.textContent).toContain("The agents and people could not be read because Straza did not answer. Check that it is running, then reload.");
    expect(rows()).toHaveLength(50);
    await userEvent.click(screen.getByRole("button", { name: "Reload" }));
    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
  });

  it.each([
    ["the first read", [], () => vi.mocked(listRecordedUsers), "The agents and people could not be read: bad gateway. Reload to try again."],
    ["the conversations of a user", ["user", "u-1"], () => vi.mocked(listRecorded), "The recorded conversations could not be read: bad gateway. Reload to try again."],
  ] as const)("says that %s failed", async (_name, rest, read, want) => {
    read().mockRejectedValue(Object.assign(new Error("bad gateway"), { status: 502 }));
    await mount([...rest]);
    expect((await screen.findByRole("status")).textContent).toContain(want);
    expect(document.querySelector("[data-empty-state]")).toBeNull();
  });

  it.each([
    ["agents and people", [], () => vi.mocked(listRecordedUsers), "The agents and people could not be read: "],
    ["conversations", ["user", "u-1"], () => vi.mocked(listRecorded), "The recorded conversations could not be read: "],
  ] as const)("shows why the text of the %s was not sent, and no empty list", async (_name, rest, read, want) => {
    const says = "strazad could not write the audit record of this read, so it did not send the recorded text. Check that the database takes writes, then try again.";
    read().mockRejectedValue(new ApiError(says, 503));
    await mount([...rest]);
    expect((await screen.findByRole("status")).textContent).toContain(want + says);
    expect(document.querySelector("[data-empty-state]")).toBeNull();
    expect(rows()).toHaveLength(0);
  });

  it("says that the numbers can still grow while older calls are read", async () => {
    const real = recorded(company());
    vi.mocked(listRecordedUsers).mockImplementation(async (f) => ({ ...(await real.listRecordedUsers(f as never)), indexing: true }) as never);
    await mount();
    expect(document.querySelector("[data-indexing]")?.textContent).toBe("Straza is still reading older tool calls. The numbers of denied calls and approvals can still grow.");
  });
});

describe("what an empty list says", () => {
  it("says that nothing is recorded yet only when nothing is, and opens the policies", async () => {
    serve([]);
    await mount();
    expect(await screen.findByText("Nothing is recorded yet. A policy with recording turned on starts it.")).toBeTruthy();
    expect(lastTalks()).toEqual({ limit: 1 });
    expect(screen.queryByRole("tab")).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Open policies" }));
    expect(here()).toBe(pathFor("policies"));
  });

  it("does not say it when an older conversation is there", async () => {
    serve(company(1).map((r) => ({ ...r, last_at: "2026-01-01T00:00:00Z" })));
    await mount();
    expect(await screen.findByText("No conversation matches these filters.")).toBeTruthy();
    expect(screen.queryByText(/^Nothing is recorded yet/)).toBeNull();
  });

  it("offers no policies to a role that cannot open them", async () => {
    seat.areas = { transcripts: true };
    serve([]);
    await mount();
    await screen.findByText(/^Nothing is recorded yet/);
    expect(screen.queryByRole("button", { name: "Open policies" })).toBeNull();
  });

  it("says that nobody and no conversation matches the filters", async () => {
    serve(company().map((r) => ({ ...r, live: undefined })));
    await mount();
    await userEvent.click(segment("live"));
    expect(await screen.findByText("Nobody matches these filters.")).toBeTruthy();
    await userEvent.click(tab(/^Conversations/));
    expect(await screen.findByText("No conversation matches these filters.")).toBeTruthy();
  });
});

describe("what a missing right leaves out", () => {
  const all = { transcripts: true, audit: true, sessions: true, identity: true, policy: true } as Record<string, true>;
  const without = (area: string) => Object.fromEntries(Object.entries(all).filter(([k]) => k !== area)) as Record<string, true>;
  const missing = () => document.querySelector("[data-missing]")?.textContent;

  it("audit: the numbers, their segments and the sort", async () => {
    seat.areas = without("audit");
    await mount();
    expect(lastUsers()).toMatchObject({ sort: "last", order: "desc" });
    expect(heads()).toEqual(["Name", "Sponsor", "Machine", "Latest conversation", "Conversations", "Last active"]);
    expect([...document.querySelectorAll("[data-had]")].map((s) => s.textContent)).toEqual(["All", "Live now 6"]);
    expect(missing()).toBe("Denied calls and approvals are not shown, because your role does not include Audit.");
    await userEvent.click(rows()[0]);
    await waitFor(() => expect(heads()).toEqual(["First question", "Machine", "Folder", "Last activity"]));
  });

  it("sessions: the machine, the folder and their filters", async () => {
    seat.areas = without("sessions");
    await mount();
    expect(heads()).not.toContain("Machine");
    expect(missing()).toBe("Machines and folders are not shown, because your role does not include Sessions.");
    await userEvent.click(screen.getByRole("button", { name: "Filter" }));
    expect([...document.querySelectorAll("[data-field]")].map((f) => f.textContent)).toEqual(["Type", "Sponsor", "Swarm", "Harness"]);
    await userEvent.keyboard("{Escape}");
    await userEvent.click(rows()[0]);
    // The page of one user has no filter left.
    await waitFor(() => expect(heads()).toEqual(["First question", "Actions", "Result", "Last activity"]));
    expect(screen.queryByRole("button", { name: "Filter" })).toBeNull();
  });

  it("identity: the sponsor, the groups, their filters and Open user", async () => {
    seat.areas = without("identity");
    await mount();
    expect(heads()).not.toContain("Sponsor");
    expect(screen.queryByRole("button", { name: "Group by" })).toBeNull();
    expect(missing()).toBe("Sponsors and swarms are not shown, because your role does not include Users and Roles.");
    await userEvent.click(screen.getByRole("button", { name: "Filter" }));
    expect([...document.querySelectorAll("[data-field]")].map((f) => f.textContent)).toEqual(["Type", "Harness", "Machine", "Folder"]);
    await userEvent.keyboard("{Escape}");
    await userEvent.click(rows()[0]);
    await screen.findByRole("heading", { level: 2, name: "bot-000" });
    expect(screen.queryByRole("button", { name: "Open user" })).toBeNull();
  });

  it("nothing: no line", async () => {
    await mount();
    expect(missing()).toBeUndefined();
  });
});

describe("the keyboard", () => {
  it("walks the rows with the arrows, from the search field on", async () => {
    await mount();
    act(() => field().focus());
    await userEvent.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(field());
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rows()[0]);
    await userEvent.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(rows()[0]);
    await userEvent.keyboard("{ArrowDown}{ArrowDown}");
    expect(document.activeElement).toBe(rows()[2]);
    expect(rows().every((r) => r.tabIndex === 0)).toBe(true);
  });

  it("closes the menu with Escape, then clears the search, then goes back", async () => {
    await mount();
    await userEvent.click(row("u-10"));
    await waitFor(() => expect(heads()[0]).toBe("First question"));
    await userEvent.type(field(), "bank{Enter}");
    await waitFor(() => expect(lastTalks()).toMatchObject({ q: "bank" }));
    await userEvent.click(screen.getByRole("button", { name: "Last 7 days" }));
    await screen.findByRole("menu");
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(field().value).toBe("bank");
    await userEvent.keyboard("{Escape}");
    expect(field().value).toBe("");
    expect(here()).toMatch(/\/user\/u-10$/);
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(here()).toBe(pathFor("transcripts")));
    await waitFor(() => expect(document.activeElement).toBe(row("u-10")));
    // The lists have no step before them.
    await userEvent.keyboard("{Escape}");
    expect(here()).toBe(pathFor("transcripts"));
  });

  it("changes the tab with the arrows and keeps the segment", async () => {
    await mount();
    await userEvent.click(segment("denied"));
    act(() => tab(/^Agents and people/).focus());
    await userEvent.keyboard("{ArrowRight}");
    await waitFor(() => expect(lastTalks()).toMatchObject({ had: "denied" }));
    expect(document.activeElement).toBe(tab(/^Conversations/));
  });
});

// The router's own subscriber set outlives a test, so the last one leaves
// the screen the way a person does.
describe("leaving", () => {
  it("starts again after another screen", async () => {
    await mount();
    await userEvent.click(segment("denied"));
    act(() => navigate("sessions"));
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("sessions");
    act(() => navigate("transcripts"));
    await waitFor(() => expect(segment("all").getAttribute("aria-pressed")).toBe("true"));
  });
});
