import { describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { EnrollSheet } from "./approver-enroll-sheet";
import { type SelfAnswer, readSelf, selfDevices, selfEnrollToken } from "@/lib/api";
import { CREATE_QR } from "@/lib/approval-words";

// loads counts how often the sheet asked for the file that draws the QR code.
// strazad answers a file of another version with a module that reloads the
// page, so the sheet must hold this file before a code is created: a reload
// after the mint takes the one-time code off the screen.
const stub = vi.hoisted(() => ({ loads: 0 }));

vi.mock("@/lib/api", async (orig) => ({
  ...(await orig<typeof import("@/lib/api")>()),
  readSelf: vi.fn(),
  selfDevices: vi.fn(),
  selfEnrollToken: vi.fn(),
}));
vi.mock("@/vendor/qrcodegen.js", () => { stub.loads++; return { default: {} }; });

const alice: SelfAnswer = { username: "alice", user_kind: "human", admin_grants: "full", enroll_channels: ["browser", "mobile"], sponsored: [] };

describe("the file that draws the QR code", () => {
  it("is held when the sheet is open, before a code is created", async () => {
    vi.mocked(readSelf).mockResolvedValue(alice);
    vi.mocked(selfDevices).mockResolvedValue({ devices: [] });
    render(<EnrollSheet open onOpenChange={() => undefined} />);
    const create = await screen.findByRole("button", { name: new RegExp(CREATE_QR) });
    await waitFor(() => expect((create as HTMLButtonElement).disabled).toBe(false));
    expect(selfEnrollToken).not.toHaveBeenCalled();
    await waitFor(() => expect(stub.loads).toBe(1), { timeout: 2000 });
  });
});
