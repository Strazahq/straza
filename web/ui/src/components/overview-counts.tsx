import { Tag } from "@/components/chip";
import { KIND_ICON } from "@/components/kind-icon";
import { Door, Panel, PanelNote } from "@/components/overview-parts";
import { BeforePill, NamesCut, type Shown, WindowPill } from "@/components/overview-decisions";
import type { AppRow } from "@/lib/api";
import {
  APPROVALS_TITLE, APPROVAL_LABEL, HARNESS_TOOLS, SERVERS_TITLE, SERVER_COLUMN, approvalsHelp, approvalsNone, nfmt, seatLine, serversHelp, serversNone,
} from "@/lib/config-words";
import { isPlainClick, navigate, pathFor } from "@/lib/router";

// The two statistics panels under the decisions: how the approval requests
// of the window ended, and the servers with the most tool calls. Both
// follow the window on the switch and carry its pill. A field the block
// does not carry, or a block that has not arrived, claims no count.

const APPROVAL_TONE = { approved: "chart-allowed", denied: "chart-denied", expired: "chart-expired" } as const;

// ApprovalRequests counts the requests that ended in the window, by how
// they ended, each with the count of the period before when the server
// sends it, and a door to Approvals.
export function ApprovalRequests({ shown }: { shown: Shown }) {
  const { win, block, why } = shown;
  const a = block?.approvals;
  const then = block?.approvalsBefore;
  return <Panel name="approvals" title={APPROVALS_TITLE} lead={<WindowPill win={win} />} help={approvalsHelp(win)} right={<Door to="approvals" />}>
    {a ? a.approved + a.denied + a.expired === 0 ? <PanelNote>{approvalsNone(win)}</PanelNote> : <div className="overview-approval-totals">
      {(["approved", "denied", "expired"] as const).map((k) => <div key={k} data-approval={k}>
        <b>{nfmt(a[k])}</b><span className="total-label"><i className={"chart-swatch " + APPROVAL_TONE[k]} aria-hidden="true" />{APPROVAL_LABEL[k]}</span>
        {then && <BeforePill now={a[k]} before={then[k]} win={win} />}
      </div>)}
    </div> : why === "denied" ? <PanelNote>{seatLine(APPROVALS_TITLE, "config")}</PanelNote> : null}
  </Panel>;
}

// ServerName is a server's tag, a link to its page when this session can
// see the server in its list.
function ServerName({ name, apps }: { name: string; apps: AppRow[] | null }) {
  const id = apps?.find((a) => a.name === name)?.id;
  const tag = <Tag icon={KIND_ICON.server}>{name}</Tag>;
  if (!id) return tag;
  return <a href={pathFor("servers", [id])} className="overview-server-link" onClick={(e) => { if (!isPlainClick(e)) return; e.preventDefault(); navigate("servers", [id]); }}>{tag}</a>;
}

// CallsByServer lists the servers with the most tool calls in the window,
// the harness tools as a row of their own with no failed count. The table
// keeps its heads in every state.
export function CallsByServer({ shown, apps }: { shown: Shown; apps: AppRow[] | null }) {
  const { win, block, why } = shown;
  const rows = block?.servers || [];
  const note = block?.servers ? serversNone(win) : why === "denied" ? seatLine(SERVERS_TITLE, "config") : "";
  return <Panel name="servers" title={SERVERS_TITLE} lead={<><WindowPill win={win} /><NamesCut block={block} /></>} help={serversHelp(win)} flush>
    <table className="w-full table-fixed text-dense"><colgroup><col style={{ width: "46%" }} /><col style={{ width: "18%" }} /><col style={{ width: "18%" }} /><col style={{ width: "18%" }} /></colgroup>
      <thead><tr className="border-b border-border"><th className="text-left">{SERVER_COLUMN.server}</th><th className="text-right">{SERVER_COLUMN.calls}</th><th className="text-right">{SERVER_COLUMN.denied}</th><th className="text-right">{SERVER_COLUMN.failed}</th></tr></thead>
      <tbody>{rows.length ? rows.map((r) => <tr key={r.app} data-server={r.app} className="border-b border-border last:border-b-0">
        <td>{r.app ? <ServerName name={r.app} apps={apps} /> : <span className="text-muted-foreground">{HARNESS_TOOLS}</span>}</td>
        <td className="text-right tabular-nums">{nfmt(r.calls)}</td><td className="text-right tabular-nums">{nfmt(r.denied)}</td><td className="text-right tabular-nums">{r.app ? nfmt(r.failed) : ""}</td>
      </tr>) : <tr><td colSpan={4} className="overview-table-empty">{note && <PanelNote>{note}</PanelNote>}</td></tr>}</tbody>
    </table>
  </Panel>;
}
