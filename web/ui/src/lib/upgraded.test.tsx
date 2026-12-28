import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { UPGRADED, isUpgraded } from "./upgraded";

// The module that strazad answers for a script of another version. It is no
// part of this build, so the suite runs its text with a page of its own.
const served = (name: string) => readFileSync(join(dirname(fileURLToPath(import.meta.url)), "../../../../internal/server/console", name), "utf8");
const MODULE = served("reload.js");
const AsyncFunction = (async () => undefined).constructor as new (...args: string[]) => (...args: unknown[]) => Promise<void>;
const KEY = "straza.reload";
const NOW = 1_800_000_000_000;

type Store = { getItem: (k: string) => string | null; setItem: (k: string, v: string) => void };

function storeOf(first?: string): Store & { kept: Map<string, string> } {
  const kept = new Map<string, string>(first === undefined ? [] : [[KEY, first]]);
  return { kept, getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => { kept.set(k, v); } };
}

// The timers that a module set. A page that is left has none, so they end with
// the test that loaded it.
const timers: ReturnType<typeof setTimeout>[] = [];
const later = (f: () => void, ms: number) => { timers.push(setTimeout(f, ms)); };

// Page is one loaded page: its own window, and the storage of its tab, which
// outlives it.
function pageOf(store: Store | (() => Store)) {
  const window = {};
  const reload = vi.fn();
  const run = async (): Promise<string> => {
    const body = new AsyncFunction("window", "location", "stores", "setTimeout", MODULE.replaceAll("sessionStorage", "stores()"));
    const end = body(window, { reload }, typeof store === "function" ? store : () => store, later).then(() => "finished", (e: Error) => e.message);
    return Promise.race([end, new Promise<string>((r) => setTimeout(() => r("waits"), 0))]);
  };
  return { reload, run };
}

const root = () => document.getElementById("root") as HTMLElement;

describe("the module for a script of another version", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: NOW });
    document.body.innerHTML = '<div id="root"><p>A screen</p></div>';
  });
  afterEach(() => {
    timers.splice(0).forEach(clearTimeout);
    vi.useRealTimers();
  });

  it.each([
    ["no reload before", undefined],
    ["a reload 30 seconds ago", String(NOW - 30_000)],
    ["a stored value that is no time", "soon"],
  ])("reloads the page once and never finishes the import after %s", async (_, stored) => {
    const store = storeOf(stored);
    const page = pageOf(store);
    expect(await page.run()).toBe("waits");
    expect(page.reload).toHaveBeenCalledTimes(1);
    expect(store.kept.get(KEY)).toBe(String(NOW));
    expect(root().textContent).toBe("A screen");
  });

  it.each([
    ["a reload just now", String(NOW)],
    ["a reload 29 seconds ago", String(NOW - 29_999)],
    ["a stored time in the future", String(NOW + 3_600_000)],
  ])("fails with the sentence and does not reload after %s", async (_, stored) => {
    const page = pageOf(storeOf(stored));
    expect(await page.run()).toBe(UPGRADED);
    expect(page.reload).not.toHaveBeenCalled();
    expect(root().textContent).toBe("A screen");
  });

  it.each([
    ["the browser refuses the storage", () => { throw new Error("The operation is insecure."); }],
    ["the storage takes no value", () => ({ getItem: () => null, setItem: () => { throw new Error("QuotaExceededError"); } })],
    ["the storage drops the value", () => ({ getItem: () => null, setItem: () => undefined })],
  ])("fails with the sentence and does not reload when %s", async (_, store) => {
    const page = pageOf(store);
    expect(await page.run()).toBe(UPGRADED);
    expect(page.reload).not.toHaveBeenCalled();
  });

  it("lets two files that one click asks for share one reload", async () => {
    const page = pageOf(storeOf());
    expect(await Promise.all([page.run(), page.run()])).toEqual(["waits", "waits"]);
  });

  it("stops a tab whose every load gets the module after one reload", async () => {
    const store = storeOf();
    const first = pageOf(store);
    expect(await first.run()).toBe("waits");
    const second = pageOf(store);
    expect(await second.run()).toBe(UPGRADED);
    expect(first.reload).toHaveBeenCalledTimes(1);
    expect(second.reload).not.toHaveBeenCalled();
  });

  it("writes the sentence into a page that shows nothing", async () => {
    root().replaceChildren();
    await pageOf(storeOf(String(NOW))).run();
    expect(root().textContent).toBe(UPGRADED);
    expect(root().querySelector("[role=alert]")).toBeTruthy();
  });

  it("writes the sentence once the error has emptied the page", async () => {
    await pageOf(storeOf(String(NOW))).run();
    root().replaceChildren();
    await vi.waitFor(() => expect(root().textContent).toBe(UPGRADED), { timeout: 3000 });
  });
});

describe("the first script of both entry pages", () => {
  const link = new SyntaxError("The requested module './index.js' does not provide an export named 'nr'");

  it.each([
    ["asks for the module when the files of an empty page came from two versions", "", link, ["../reload.js"]],
    ["leaves a page alone that has drawn something", "<p>A screen</p>", link, []],
    ["leaves every other error of an empty page alone", "", new TypeError("p.some is not a function"), []],
  ])("%s", (_, drawn, error, asked) => {
    document.body.innerHTML = '<div id="root">' + drawn + "</div>";
    const load = vi.fn();
    const heard: ((e: unknown) => void)[] = [];
    new Function("addEventListener", "load", served("first.js").replace("import(", "load("))((_type: string, f: (e: unknown) => void) => heard.push(f), load);
    heard.forEach((f) => f({ error }));
    expect(load.mock.calls.map((c) => c[0])).toEqual(asked);
  });
});

describe("isUpgraded", () => {
  const report = (payload: Error) => window.dispatchEvent(Object.assign(new Event("vite:preloadError", { cancelable: true }), { payload }));

  it("knows the module's error and a load whose files came from two versions", () => {
    expect(isUpgraded(new Error(UPGRADED))).toBe(true);
    const link = new SyntaxError("The requested module './table.js' does not provide an export named 'nr'");
    expect(isUpgraded(link)).toBe(false);
    report(link);
    expect(isUpgraded(link)).toBe(true);
  });

  it("leaves every other failure to the screen's own words", () => {
    const network = new TypeError("Failed to fetch dynamically imported module");
    report(network);
    expect(isUpgraded(network)).toBe(false);
    expect(isUpgraded(new SyntaxError("Unexpected token < in JSON at position 0"))).toBe(false);
    expect(isUpgraded(new Error("config.oidc is undefined"))).toBe(false);
  });
});
