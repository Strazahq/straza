import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ServerPage } from "./server-page";
import type { ChangeSheetProps } from "@/components/server-change-sheet";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type AppRow, getConfig, listApps, listAudit, listBindings, listChanges, listRoles, listSecrets, listTools, listUsers, setSecret } from "@/lib/api";
import { mayChange, mayWrite } from "@/lib/session";
import { ACCOUNT, OTHER_ACCOUNT, keyFile } from "@/test/publish-fixture";

// The Server authentication card of a live server and a pasted key of
// another account: the card compares before it sends the key, and its button
// changes the server's account first and stores the key once that is live.

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  listApps: vi.fn(), listTools: vi.fn(), listBindings: vi.fn(), listAudit: vi.fn(), listChanges: vi.fn(), listSecrets: vi.fn(), listRoles: vi.fn(), listUsers: vi.fn(), getConfig: vi.fn(), setSecret: vi.fn(),
}));
vi.mock("@/lib/session", async (orig) => ({ ...(await orig<typeof import("@/lib/session")>()), adminAreas: () => null, mayWrite: vi.fn(), mayChange: vi.fn() }));
vi.mock("@/lib/router", async (orig) => ({ ...(await orig<typeof import("@/lib/router")>()), navigate: vi.fn() }));
vi.mock("@/lib/notify", () => ({ notify: { ok: vi.fn(), warn: vi.fn(), failed: vi.fn() } }));
vi.mock("@/components/origin-line", () => ({ OriginLine: () => null }));
// The sheet's own suite reads what fill does to its fields. Here it says
// what it was opened with, and a button for each way it ends.
vi.mock("@/components/server-change-sheet", () => ({
  ChangeSheet: ({ which, fill, onClose, onSaved }: ChangeSheetProps) => (
    <div role="dialog" data-change-sheet={which} data-fill={JSON.stringify(fill ?? null)}>
      <button onClick={() => { onSaved(); onClose(); }}>publish it</button>
      <button onClick={onClose}>close it</button>
    </div>
  ),
}));

const server = (serviceToken: object): AppRow => ({
  id: "app-1", name: "desk", runtime: "rest", version: "0", status: "running", tools: [], offered: [], reached_by: ["desk-read"], url: "https://api.example.com",
  manifest: { metadata: { name: "desk" }, straza: { runtime: { kind: "rest", rest: { baseUrl: "https://api.example.com", tools: [] } }, credential: { kind: "service_token", serviceToken } } },
});
const CLIENT = { grant: "assertion", tokenUrl: "https://login.example.com/token", clientId: OTHER_ACCOUNT };
const SIGNER = { grant: "self_signed", keyId: "A", issuer: "5a1c" };

const open = async (serviceToken: object, value: string) => {
  vi.mocked(listApps).mockResolvedValue([server(serviceToken)]);
  render(<TooltipProvider><ServerPage id="app-1" /></TooltipProvider>);
  await userEvent.click(await screen.findByRole("button", { name: "Set one" }));
  await userEvent.click(screen.getByLabelText("secret"));
  await userEvent.paste(value);
};
const block = () => document.querySelector("[data-foreign-key]");
const said = () => [...(block()?.querySelectorAll("dt, dd") || [])].map((x) => x.textContent);
const storeIt = () => screen.getByRole("button", { name: "Store it" }) as HTMLButtonElement;
const use = () => screen.queryByRole("button", { name: "Use the account of the key" });
const sheet = () => document.querySelector("[data-change-sheet]");

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(mayWrite).mockReturnValue(true);
  vi.mocked(mayChange).mockReturnValue(true);
  for (const fn of [listTools, listBindings, listAudit, listSecrets, listRoles]) vi.mocked(fn as typeof listTools).mockResolvedValue([]);
  vi.mocked(listChanges).mockResolvedValue({ changes: [] });
  vi.mocked(listUsers).mockResolvedValue({ items: [], next_cursor: "" });
  vi.mocked(getConfig).mockResolvedValue({});
  vi.mocked(setSecret).mockResolvedValue({ id: "s1", scope: "app", role: "", fingerprint: "a1c4" });
});

describe("a key of another account on the card of a live server", () => {
  it.each<[string, object, string[]]>([
    ["the client id", CLIENT, ["Key", ACCOUNT, "Client id", OTHER_ACCOUNT]],
    ["the issuer of a token Straza signs", SIGNER, ["Key", ACCOUNT, "Issuer", "5a1c"]],
  ])("is shown beside %s and not sent", async (_name, token, want) => {
    await open(token, keyFile(ACCOUNT));
    expect(block()?.querySelector("p")?.textContent).toBe("The key is for another account");
    expect(said()).toEqual(want);
    expect(storeIt().disabled).toBe(true);
    await userEvent.click(storeIt());
    expect(setSecret).not.toHaveBeenCalled();
  });

  it("changes the account first, and stores the key once that change is live, with no second paste", async () => {
    await open(CLIENT, keyFile(ACCOUNT));
    await userEvent.click(use() as HTMLElement);
    await waitFor(() => expect(sheet()).not.toBeNull());
    expect([sheet()?.getAttribute("data-change-sheet"), sheet()?.getAttribute("data-fill")]).toEqual(["credential", JSON.stringify({ clientId: ACCOUNT })]);
    expect(setSecret).not.toHaveBeenCalled();
    vi.mocked(listApps).mockResolvedValue([server({ ...CLIENT, clientId: ACCOUNT })]);
    await userEvent.click(screen.getByText("publish it"));
    await waitFor(() => expect(setSecret).toHaveBeenCalledWith("app-1", keyFile(ACCOUNT), ""));
    expect(setSecret).toHaveBeenCalledTimes(1);
    expect(sheet()).toBeNull();
    await waitFor(() => expect(screen.queryByLabelText("secret")).toBeNull());
  });

  it("stores nothing when the sheet closes with no change published, and opens it empty the next time", async () => {
    await open(CLIENT, keyFile(ACCOUNT));
    await userEvent.click(use() as HTMLElement);
    await userEvent.click(await screen.findByText("close it"));
    expect(sheet()).toBeNull();
    expect(setSecret).not.toHaveBeenCalled();
    expect(said()).toEqual(["Key", ACCOUNT, "Client id", OTHER_ACCOUNT]);
    await userEvent.click(screen.getByRole("button", { name: "Change server authentication" }));
    await waitFor(() => expect(sheet()?.getAttribute("data-fill")).toBe("null"));
    await userEvent.click(screen.getByText("publish it"));
    expect(setSecret).not.toHaveBeenCalled();
  });

  it("offers no change to the server's own admin, whom Straza refuses it", async () => {
    vi.mocked(mayWrite).mockReturnValue(false);
    await open(CLIENT, keyFile(ACCOUNT));
    expect([!!block(), use()]).toEqual([true, null]);
  });

  it.each<[string, object, string]>([
    ["the same account", { ...CLIENT, clientId: ACCOUNT }, keyFile(ACCOUNT)],
    ["a PEM, which names no account", CLIENT, "-----BEGIN WORDS----- not a key -----END WORDS-----"],
    ["text that is no key, which Straza refuses itself", CLIENT, "hunter"],
    ["a client secret", { ...CLIENT, grant: "secret" }, keyFile(ACCOUNT)],
  ])("stores %s as before", async (_name, token, value) => {
    await open(token, value);
    expect(block()).toBeNull();
    await userEvent.click(storeIt());
    expect(setSecret).toHaveBeenCalledWith("app-1", value, "");
  });
});
