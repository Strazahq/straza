import { expect, it, vi } from "vitest";
import { render, waitFor } from "@testing-library/react";
import { ApprovalDialog } from "./approval-dialog";
import { TooltipProvider } from "@/components/ui/tooltip";
import { type ApprovalRow, getPolicy } from "@/lib/api";

// loads counts how often the dialog asked for the file that reads a rule.
// strazad answers a file of another version with a module that reloads the
// page, so the dialog must ask for it when it opens: a reload after a slow
// read of the policy would take the reason that a person types by then.
const stub = vi.hoisted(() => ({ loads: 0 }));

vi.mock("@/lib/api", async (orig) => ({ ...(await orig<typeof import("@/lib/api")>()), getPolicy: vi.fn() }));
vi.mock("@/lib/policy-model", () => { stub.loads++; return { rulesOf: () => [], openDoc: () => null }; });

it("asks for the file that reads the rule when a ticket opens, and not after the policy came", async () => {
  vi.mocked(getPolicy).mockReturnValue(new Promise(() => undefined));
  const at = (s: number) => new Date(Date.now() + s * 1000).toISOString();
  const ticket: ApprovalRow = {
    id: "apr_ticket", state: "pending", class: "ticket", createdAt: at(-60), expiresAt: at(86340), decidedAt: null, user: "u-joe", username: "joe",
    session: "0199c1a2-7e3f-7000-8000-000000000001", rule: "env-ticket", set: "dev-guardrails", lane: "gateway", summary: "mcp.call demo-tools:get-env",
    justification: "", approverRoles: [], approverUsers: ["alice"], selfApproval: false, mode: "approve", decidedBy: "", decidedByName: "",
  };
  render(
    <TooltipProvider>
      <ApprovalDialog
        row={ticket} open onOpenChange={() => undefined} seat={{ user: "alice", roles: ["straza-admin"] }} holders={{}} isMine isStuck={false}
        decide={vi.fn()} get={vi.fn()} onDecided={vi.fn()} reread={vi.fn()}
      />
    </TooltipProvider>,
  );
  await waitFor(() => expect(getPolicy).toHaveBeenCalledWith("dev-guardrails"));
  await waitFor(() => expect(stub.loads).toBe(1), { timeout: 2000 });
});
