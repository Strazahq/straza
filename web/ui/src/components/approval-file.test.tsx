import { expect, it, vi } from "vitest";
import { render } from "@testing-library/react";
import { ApprovalDialog } from "./approval-dialog";
import { TooltipProvider } from "@/components/ui/tooltip";
import type { ApprovalRow } from "@/lib/api";

// A call that sends a file asks for an approval with the file described in
// the place of the argument, as File.String of internal/filesend writes it.
// The approver reads the whole of it: the name, the size, the type and the
// start of the SHA-256.

vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), getPolicy: vi.fn(() => new Promise(() => undefined)) }));

const FILE = "app.aab, 26.1 MB, application/zip, SHA-256 3f5a9c0b12de";
const args = JSON.stringify({ body: FILE, packageName: "com.example.notes" }, null, 2);
const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();
const row: ApprovalRow = {
  id: "apr_file", state: "pending", createdAt: at(-5), expiresAt: at(100), decidedAt: null,
  user: "u-joe", username: "joe", session: "0199c1a2-7e3f-7000-8000-000000000001", rule: "hold-uploads", set: "play", lane: "gateway",
  summary: "mcp.call play:bundle_upload", justification: "", approverRoles: [], approverUsers: ["alice"], selfApproval: false, mode: "approve",
  decidedBy: "", decidedByName: "", argsPreview: args, argsTruncated: false, argsBytes: args.length,
};

it("shows an approver the file that a call would send", () => {
  render(<TooltipProvider><ApprovalDialog row={row} open onOpenChange={vi.fn()} seat={{ user: "alice", roles: ["straza-admin"] }} holders={{}} isMine={false} isStuck={false} decide={vi.fn()} get={vi.fn()} onDecided={vi.fn()} reread={vi.fn()} /></TooltipProvider>);
  expect(document.body.textContent).toContain(FILE);
});
