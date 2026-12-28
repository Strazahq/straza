import * as React from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { FilterMenu } from "./lists-filter";
import { type ConversationFilter, type ValueField, listFilterValues } from "@/lib/conversations";
import { type FieldKey, type Fields, startView } from "@/lib/transcript-lists";

vi.mock("@/lib/conversations", () => ({ listFilterValues: vi.fn() }));

const ALL: FieldKey[] = ["kind", "sponsor", "swarm", "harness", "host", "folder"];
const MACHINES = Array.from({ length: 643 }, (_, i) => "runner-" + String(i + 1).padStart(3, "0"));

// answer is a server with 643 machines, two sponsors and three harnesses.
async function answer(field: ValueField, find: string, f: ConversationFilter & { limit?: number }) {
  const values: Record<ValueField, string[]> = { host: MACHINES, sponsor: ["carol", "joe"], swarm: ["claims"], harness: ["claude-code", "codex", "own-kit"], folder: [] };
  const found = values[field].filter((v) => v.includes(find.toLowerCase()));
  return { items: found.slice(0, f.limit || 8).map((value, i) => ({ value, count: 1200 - i })), total: found.length };
}

let fields: Fields = {};
function Menu({ start = {}, show = ALL }: { start?: Fields; show?: FieldKey[] }) {
  const [view, setView] = React.useState({ ...startView({ audit: true, sessions: true, identity: true, policies: true }), fields: start });
  fields = view.fields;
  return <FilterMenu view={view} since={() => "2026-12-15T14:31:00.123Z"} fields={show} onChange={setView} />;
}
const open = async (field?: string) => {
  await userEvent.click(screen.getByRole("button", { name: "Filter" }));
  if (field) await userEvent.click(screen.getByRole("button", { name: field }));
};
const values = () => [...document.querySelectorAll("[data-value]")].map((b) => b.textContent);
const chosen = () => document.querySelector("[data-field][aria-pressed=true]")?.textContent;

describe("the filter menu", () => {
  beforeEach(() => { vi.mocked(listFilterValues).mockReset().mockImplementation(answer); });

  it("lists the fields left and the values of the chosen one right, with their counts", async () => {
    render(<Menu />);
    await open();
    expect(chosen()).toBe("Sponsor");
    await waitFor(() => expect(values()).toEqual(["carol1,200", "joe1,199", "No sponsor"]));
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Find in sponsor" }));
    await userEvent.click(screen.getByRole("button", { name: "Machine" }));
    await waitFor(() => expect(values()).toHaveLength(8));
    expect(screen.getByText("635 more. Type to find one.")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Find in machine" }));
  });

  it("asks strazad once after the last key, for the typed text", async () => {
    render(<Menu />);
    await open("Machine");
    await waitFor(() => expect(values()).toHaveLength(8));
    const before = vi.mocked(listFilterValues).mock.calls.length;
    await userEvent.type(screen.getByRole("textbox", { name: "Find in machine" }), "runner-64");
    await waitFor(() => expect(values()).toEqual(["runner-6401,200", "runner-6411,199", "runner-6421,198", "runner-6431,197"]));
    expect(vi.mocked(listFilterValues).mock.calls.length).toBe(before + 1);
    expect(vi.mocked(listFilterValues).mock.lastCall?.slice(0, 2)).toEqual(["host", "runner-64"]);
    expect(screen.queryByText(/more\. Type to find one\./)).toBeNull();
    await userEvent.type(screen.getByRole("textbox", { name: "Find in machine" }), "x");
    expect(await screen.findByText("Nothing has this name.")).toBeTruthy();
  });

  it("drops the values of an older text that come late", async () => {
    render(<Menu />);
    await open("Machine");
    await waitFor(() => expect(values()).toHaveLength(8));
    let late!: () => void;
    vi.mocked(listFilterValues).mockImplementationOnce((f, _find, x) => new Promise((r) => { late = () => void answer(f, "runner-1", x).then(r); }));
    const find = screen.getByRole("textbox", { name: "Find in machine" });
    await userEvent.type(find, "runner-1");
    await waitFor(() => expect(late).toBeTruthy());
    await userEvent.type(find, "11");
    await waitFor(() => expect(values()).toEqual(["runner-1111,200"]));
    await act(async () => late());
    expect(values()).toEqual(["runner-1111,200"]);
  });

  it.each<[string, Fields, string, string, Fields]>([
    ["a value", {}, "Sponsor", "carol", { sponsor: "carol" }],
    ["the users without one", {}, "Swarm", "No swarm", { none: "swarm" }],
    ["the users without one beside those without the other", { none: "sponsor" }, "Swarm", "No swarm", { none: "sponsor,swarm" }],
    ["a kind, which needs no read", {}, "Type", "People", { kind: "person" }],
    ["another value of a field", { sponsor: "joe" }, "Sponsor", "carol", { sponsor: "carol" }],
    ["the value that is set, which takes it off", { sponsor: "carol", host: "runner-001" }, "Sponsor", "carol", { host: "runner-001" }],
  ])("picks %s and closes", async (_name, start, field, value, want) => {
    render(<Menu start={start} />);
    await open(field);
    await userEvent.click(await screen.findByRole("button", { name: new RegExp("^" + value) }));
    expect(fields).toEqual(want);
    expect(document.querySelector("[data-filter-menu]")).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Filter" }));
  });

  it("asks under the other filters and marks what is set", async () => {
    render(<Menu start={{ sponsor: "carol", host: "runner-001" }} />);
    await open();
    await waitFor(() => expect(values()[0]).toBe("carol1,200"));
    expect(vi.mocked(listFilterValues).mock.lastCall?.[2]).toMatchObject({ since: "2026-12-15T14:31:00.123Z", host: "runner-001" });
    expect(vi.mocked(listFilterValues).mock.lastCall?.[2].sponsor).toBeUndefined();
    expect(screen.getByRole("button", { name: /^carol/ }).getAttribute("aria-pressed")).toBe("true");
    expect([...document.querySelectorAll("[data-field]")].filter((b) => b.querySelector("[data-set]")).map((b) => b.textContent)).toEqual(["Sponsor", "Machine"]);
  });

  // strazad knows a harness as claude-code, and the person reads Claude Code.
  it("finds a harness by the name that is shown", async () => {
    render(<Menu />);
    await open("Harness");
    await waitFor(() => expect(values()).toEqual(["Claude Code1,200", "Codex1,199", "own-kit1,198"]));
    await userEvent.type(screen.getByRole("textbox", { name: "Find in harness" }), "claude c");
    expect(values()).toEqual(["Claude Code1,200"]);
    await userEvent.click(screen.getByRole("button", { name: /^Claude Code/ }));
    expect(fields).toEqual({ harness: "claude-code" });
  });

  it("says that the values could not be read", async () => {
    vi.mocked(listFilterValues).mockRejectedValue(Object.assign(new Error("bad gateway"), { status: 502 }));
    render(<Menu />);
    await open("Folder");
    expect((await screen.findByRole("status")).textContent).toBe("The values of this filter could not be read: bad gateway. Reload to try again.");
    expect(screen.queryByText("Nothing has this name.")).toBeNull();
  });

  it("walks the values with the arrows and closes with Escape", async () => {
    render(<Menu show={["host", "folder"]} />);
    await open();
    expect(chosen()).toBe("Machine");
    await waitFor(() => expect(values()).toHaveLength(8));
    await userEvent.keyboard("{ArrowDown}{ArrowDown}");
    expect(document.activeElement?.textContent).toBe("runner-0021,199");
    await userEvent.keyboard("{ArrowUp}{ArrowUp}");
    expect(document.activeElement).toBe(screen.getByRole("textbox", { name: "Find in machine" }));
    await userEvent.keyboard("{ArrowDown}{Enter}");
    expect(fields).toEqual({ host: "runner-001" });
    await open();
    await userEvent.keyboard("{Escape}");
    expect(document.querySelector("[data-filter-menu]")).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Filter" }));
  });
});
