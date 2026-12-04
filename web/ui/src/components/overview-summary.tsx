import { ArrowRightIcon, ChevronRightIcon, SettingsIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle, SheetTrigger } from "@/components/ui/sheet";
import { KIND_ICON } from "@/components/kind-icon";
import { Door, type ChainRead } from "@/components/overview-parts";
import type { OverviewAnswer } from "@/lib/api";
import {
  CHAIN_INTACT, CHAIN_SEAT, CHAIN_UNREAD, CHAIN_UNVERIFIED, CONFIG_DENIED, CONFIG_NOTE, CONFIG_PARTIAL, CONFIG_UNREAD, type ConfigRow, GUIDE, INVENTORY, INVENTORY_ONE, NO_RECORDS_TO_VERIFY,
  OVERVIEW_TABS, PERMISSION_REQUIRED, SETTING_LABEL, VALUE_UNAVAILABLE, chainBrokenDetail, lastChecked, nfmt, postureBadge, valuesLastRead,
} from "@/lib/config-words";
import { isPlainClick, navigate, pathFor } from "@/lib/router";

// Inventory exposes current counts without mixing them with lifetime totals.
export function Inventory({ answer, denied }: { answer: OverviewAnswer | null; denied: boolean }) {
  const a = answer || {};
  // A count of one takes the singular word; the servers word follows the
  // total it counts out of.
  const word = (key: keyof typeof INVENTORY_ONE, n: number | undefined) => (n === 1 ? INVENTORY_ONE[key] : INVENTORY[key]);
  const rows = [
    { key: "servers", label: word("servers", a.apps?.total ?? a.apps?.running), count: a.apps?.running, total: a.apps?.total, icon: KIND_ICON.server },
    { key: "sessions", label: word("sessions", a.sessions?.active), count: a.sessions?.active, icon: KIND_ICON.session },
    { key: "users", label: word("users", a.users?.active), count: a.users?.active, icon: KIND_ICON.person },
    { key: "policies", label: word("policies", a.policies?.active), count: a.policies?.active, icon: KIND_ICON["policy-set"] },
  ] as const;
  return <div className="overview-inventory" data-steer="OV-05">{rows.map((r) => <a key={r.key} href={pathFor(r.key)} data-inventory={r.key} onClick={(e) => { if (!isPlainClick(e)) return; e.preventDefault(); navigate(r.key); }}>
    <r.icon size={17} aria-hidden="true" /><span>{r.count === undefined ? <>{r.key === "servers" ? INVENTORY.serversShort : r.label}: <strong>{denied ? PERMISSION_REQUIRED : VALUE_UNAVAILABLE}</strong></> : <><strong>{nfmt(r.count)}{"total" in r && r.total !== undefined ? " of " + nfmt(r.total) : ""}</strong> {r.label}</>}</span><ChevronRightIcon size={13} aria-hidden="true" />
  </a>)}</div>;
}

const settingLabel = (r: ConfigRow) => r.id === "tls" ? SETTING_LABEL.tls
  : r.id === "floor" ? r.value === "none" ? SETTING_LABEL.floorNone : SETTING_LABEL.floorAdvisory
  : (r.short || r.name) + ": " + (r.postureValue || r.value);

// ConfigurationNote keeps actual exceptions visible without repeating the posture table.
export function ConfigurationNote({ rows, denied, stale, onDetails }: { rows: ConfigRow[] | null; denied: boolean; stale?: string; onDetails: () => void }) {
  const relaxed = rows?.filter((r) => r.posture === "relaxed") || [];
  const incomplete = !rows || rows.some((r) => r.value === VALUE_UNAVAILABLE);
  const title = denied ? CONFIG_NOTE.denied : incomplete ? CONFIG_NOTE.incomplete : relaxed.length ? postureBadge(relaxed.length) : CONFIG_NOTE.none;
  // why is the reason under a title that says the values are not all here,
  // and what to do about it.
  const why = denied ? CONFIG_DENIED : !incomplete ? "" : rows ? CONFIG_PARTIAL : CONFIG_UNREAD;
  return <section className="overview-config-note" data-steer="OV-02">
    <SettingsIcon size={18} className={incomplete ? "text-unknown" : relaxed.length ? "text-warn" : "text-muted-foreground"} aria-hidden="true" />
    <div><h2>{title}</h2>{stale && <p className="overview-stale">{valuesLastRead(stale)}</p>}
      {why && <p data-config-why>{why}</p>}
      {relaxed.length > 0 && <p>{relaxed.map(settingLabel).join(" · ")}</p>}
      <Button variant="link" size="sm" className="overview-text-button" onClick={onDetails}>{OVERVIEW_TABS.system} <ArrowRightIcon size={14} /></Button>
    </div>
  </section>;
}

const RecordIcon = KIND_ICON.record;

// AuditStatus states the limited verification scope, including failure and unavailable states.
export function AuditStatus({ chain, stale, onDetails }: { chain: ChainRead; stale?: string; onDetails: () => void }) {
  const line = chain.word === "intact" ? chain.seq ? CHAIN_INTACT : NO_RECORDS_TO_VERIFY
    : chain.word === "broken" ? chainBrokenDetail(chain.seq)
    : chain.word === "seat" ? CHAIN_SEAT : chain.word === "unverified" ? CHAIN_UNVERIFIED : CHAIN_UNREAD;
  return <div className="overview-audit-status"><span className={chain.word === "broken" ? "text-danger" : undefined}><RecordIcon size={15} aria-hidden="true" />{stale ? lastChecked(stale) : ""}{line}</span><Button variant="link" size="sm" className="overview-text-button" onClick={onDetails}>{OVERVIEW_TABS.system} <ArrowRightIcon size={14} /></Button></div>;
}

// AccessGuide preserves the complete path from server configuration to a real audited call.
export function AccessGuide() {
  return <Sheet><SheetTrigger asChild><Button variant="link" size="sm" className="overview-text-button">{GUIDE.open} <ArrowRightIcon size={14} /></Button></SheetTrigger>
    <SheetContent className="overflow-y-auto"><SheetHeader><SheetTitle>{GUIDE.title}</SheetTitle><SheetDescription>{GUIDE.lede}</SheetDescription></SheetHeader>
      <ol className="overview-access-guide" data-access-guide>
        {GUIDE.steps.map((s) => <li key={s.to}>{s.line} <Door to={s.to} /></li>)}
      </ol>
    </SheetContent>
  </Sheet>;
}
