import { Pill } from "@/components/chip";
import { KIND_ICON } from "@/components/kind-icon";
import type { ApprovalRow } from "@/lib/api";
import { requesterKindOf } from "@/lib/approval-model";

// RequesterPill names who asked for an approval, with the icon of an AI agent
// or of a person. The console's list does not say which of the two asked, so
// its pill has no icon. A long name wraps, since it is never cut.
export function RequesterPill({ row }: { row: ApprovalRow }) {
  const kind = requesterKindOf(row);
  return (
    <Pill agent={kind === "agent"} icon={kind ? KIND_ICON[kind] : undefined} className="max-w-full whitespace-normal wrap-anywhere" data-requester={kind ?? ""}>
      {row.username || row.user}
    </Pill>
  );
}
