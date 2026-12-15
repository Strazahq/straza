import * as React from "react";
import type { ColumnDef } from "@tanstack/react-table";
import { DownloadIcon, Loader2Icon, RefreshCwIcon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button, DANGER_FILL } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { DataTable, plain } from "@/components/data-table";
import { FetchError, RefusedError } from "@/components/error-state";
import { PageHead } from "@/components/page-head";
import { Marked } from "@/components/code-lines";
import { RecordSheet } from "@/components/record-sheet";
import { Chip, OutcomeChip, Pill, Tag } from "@/components/chip";
import { Segmented } from "@/components/segmented";
import { type PickedUser, UserPicker } from "@/components/user-picker";
import { type ApiError, type AuditRow, listAudit, listAuditPage, overview, query, revokeSession } from "@/lib/api";
import {
  ANY_OUTCOME, CHAIN_TIP, CHAIN_UNVERIFIED, CHAIN_WORD, CHECKING_TEXT, CHECKING_WORD, EMPTY_CHAIN, EMPTY_LENS, EMPTY_LOADING, EMPTY_SEARCH, EMPTY_UNREAD, LENSES, LENS_LABEL,
  OUTCOME_COLUMN, type Row, SEARCH_PLACEHOLDER, SEARCH_TIP, SEARCH_WORD, TAIL_KEEP, TAIL_WINDOW, UNREAD_TEXT, UNREAD_WORD, UNVERIFIED_WORD,
  actionNames, callOutcomeTone, callOutcomeWord, ceRow, chainBroken, chainVerified, csvOf, effectOutcome, effectTone, effectWord, errorClassWord, foldAdjacent, httpPill, joinCallEnds, jsonlOf, loadedWords,
  matchWords, quiet, recordMissing, recordOutcome, revokeBody, revokedWords, rowLabel, rowType, searchLine, sentinelWhat, sevTone, shownReason, shownWords, systemActor, typeMatches,
} from "@/lib/audit-words";
import { canHash, verifyChain } from "@/lib/chain";
import { OUTCOME_LABEL } from "@/lib/chip-words";
import { take } from "@/lib/handoff";
import { cutOf, oneLine } from "@/lib/shell-read";
import { CUT_CHIP, moreLines } from "@/lib/what-ran-words";
import { notify } from "@/lib/notify";
import { routeByKey } from "@/lib/routes";
import { readFailed, refused } from "@/lib/say";
import { NONE, absTime } from "@/lib/words";
import { useTimeZone } from "@/lib/timezone";
import { cn, downloadText } from "@/lib/utils";

// The Audit screen: the signed chain
// as a live tail that this browser re-hashes as it arrives, a lens and a
// server search over it, and one door per record. The audit endpoint
// answers a bare array rather than the paged envelope, so the tail state
// lives here instead of in usePagedList.

const route = routeByKey("audit");

// The tail polls every second and takes up to 1000 new records a tick,
// which is more than a busy deployment writes in that time. A search reads
// the whole chain, so it is read again every 3 s only.
const TAIL_MS = 1000;
const SEARCH_MS = 3000;
const TAIL_TICK = 1000;

// A tail batch comes on screen in at most this many steps, which end inside
// one tail interval. A batch with more records moves several a step.
const REVEAL_STEPS = 10;

const CAPS = "text-caption text-muted-foreground";

const LABEL: Record<string, string> = { seq: "Seq", time: "Time", who: "Who", type: "Type", effect: OUTCOME_COLUMN, what: "Action", reason: "Reason" };

// WIDTHS fixes the columns, so the table fits a 1280 px viewport and the
// header boxes stay put while rows arrive. Action and Reason have no width,
// so they share what is left equally and a long value wraps in its cell.
// FLOOR keeps both of them about 190 px wide in a narrow window, where the
// table scrolls inside its box. Outcome holds the widest chip that carries a
// wait, "tool error", beside the widest wait callDuration writes below
// 10,000 s, "9,999 ms", on one line.
const WIDTHS: Record<string, string> = { seq: "68px", time: "84px", who: "196px", type: "80px", effect: "192px" };
const FLOOR = "1000px";

const EFFECTS: { key: string; label: string }[] = [
  { key: "", label: ANY_OUTCOME },
  { key: "allow", label: OUTCOME_LABEL.allowed },
  { key: "deny", label: OUTCOME_LABEL.denied },
];

// Tail is the verified window: the records in ascending order, the head of
// the chain the count reads, and the first record that failed re-hashing.
// Hits are the search's page, and cut says the server cut it at its size
// bound.
type Tail = { rows: AuditRow[]; head: number; broken: number; lastRead: Date | null; problem: string | null };
type Hits = { rows: AuditRow[]; cut: boolean; lastRead: Date | null; problem: string | null };

const NO_TAIL: Tail = { rows: [], head: 0, broken: 0, lastRead: null, problem: null };
const NO_HITS: Hits = { rows: [], cut: false, lastRead: null, problem: null };

// clockTime is the wall clock part of a stamp in the active zone.
const clockTime = (iso: string) => absTime(iso).slice(11, 19);

// checked re-hashes a batch the way internal/audit.Link wrote it and
// answers the seq of the first record that fails, 0 when it holds. A
// browser without WebCrypto checks nothing, and the status line says so.
async function checked(rows: AuditRow[], startPrev: string | null): Promise<number> {
  if (!canHash || rows.length === 0) return 0;
  const v = await verifyChain(rows, startPrev);
  return v.ok ? 0 : v.brokenSeq;
}

// sameRecord says two reads of one seq answer the same record with the same
// names, so the row built for the first still holds. The hash covers the
// record itself; the names are joined in by the server and may change.
const sameRecord = (a: AuditRow, b: AuditRow) =>
  a === b || (a.hash === b.hash && a.username === b.username && a.decidedByUsername === b.decidedByUsername);

// sameRecords says two answers hold the same records in the same order.
const sameRecords = (a: AuditRow[], b: AuditRow[]) => a.length === b.length && a.every((r, i) => r.seq === b[i].seq && sameRecord(r, b[i]));

// oneType is the type parameter the server search takes when the lens
// names exactly one prefix. A wider lens narrows in the browser instead,
// because the endpoint takes one type.
function oneType(lensKey: string): string | undefined {
  const lens = LENSES.find((l) => l.key === lensKey);
  return lens && lens.prefixes && lens.prefixes.length === 1 ? lens.prefixes[0] : undefined;
}

const noteOf = (lensKey: string) => LENSES.find((l) => l.key === lensKey)?.note || "";

// StatusLine is the chain or search state above the filter row: one word
// as a badge in its tone, a short count beside it, and the sentence that
// explains both on hover.
function StatusLine({ tone, word, text, tip }: { tone: "ok" | "unknown"; word: string; text: string; tip: string }) {
  return (
    <div role="status" data-chain-line={tone} title={tip || undefined} className="flex flex-wrap items-center gap-2 text-caption">
      <Chip tone={tone}>{word}</Chip>
      <span className="text-muted-foreground">{text}</span>
    </div>
  );
}

// CommandLine is a shell record's command on one line: its commands joined
// by their operators, a here-document as its opener, and the count of the
// lines the one line leaves out. The record sheet shows all of it.
function CommandLine({ tool, command, cut }: { tool: string; command: string; cut: boolean }) {
  const bound = cutOf(command);
  const one = oneLine(bound ? bound.kept : command);
  return (
    <span className="flex min-w-0 items-baseline gap-1.5" data-command-line>
      {tool && <span className="shrink-0 font-mono text-caption font-normal text-muted-foreground">{tool}</span>}
      <span className="min-w-0 truncate font-mono text-caption" title={one.text}><Marked text={one.text} /></span>
      {one.lines > 1 && <Pill className="shrink-0">{moreLines(one.lines - 1)}</Pill>}
      {cut && <Pill className="shrink-0">{CUT_CHIP}</Pill>}
    </span>
  );
}

// ActionNames are the names an action is about, each as a name tag, and the
// count of a list read as a pill, after the action's label.
function ActionNames({ row }: { row: Row }) {
  const { names, count } = actionNames(row);
  return (
    <>
      {names.map((name, i) => <Tag key={i} className="ml-1.5 max-w-full font-normal whitespace-normal [overflow-wrap:anywhere]" data-name>{name}</Tag>)}
      {count && <Pill className="ml-1.5 font-normal" data-count>{count}</Pill>}
    </>
  );
}

type Cells = {
  onUser: (username: string) => void;
  onFold: (seq: number) => void;
  onRevoke: (row: Row) => void;
  revoked: Set<string>;
};

// columnsOf builds the seven columns. The Who name and the fold toggle are
// buttons inside a row that is itself a door, so each stops the click from
// reaching the row.
function columnsOf(cells: Cells): ColumnDef<Row>[] {
  return [
    {
      id: "seq",
      header: plain("Seq"),
      cell: ({ row }) => <div className={cn("text-right font-mono tabular-nums", quiet(row.original) && "text-muted-foreground")}>{row.original.seq}</div>,
      enableHiding: false,
    },
    {
      id: "time",
      header: plain("Time"),
      cell: ({ row }) => {
        const iso = row.original.time;
        if (!iso) return <span className="text-muted-foreground">{NONE}</span>;
        return (
          <Tooltip>
            <TooltipTrigger asChild>
              <span className="cursor-default font-mono whitespace-nowrap text-text-2">{clockTime(iso)}</span>
            </TooltipTrigger>
            <TooltipContent>{absTime(iso)}</TooltipContent>
          </Tooltip>
        );
      },
    },
    {
      id: "who",
      header: plain("Who"),
      cell: ({ row }) => {
        // Entra is no user to filter by, so it is no link.
        const system = systemActor(row.original);
        if (system) return <span className="font-mono text-caption text-muted-foreground">{system}</span>;
        const name = row.original.username;
        if (!name) return <span className="text-muted-foreground">{NONE}</span>;
        // A call's end decided nothing, and its name is still the link of the call's other rows.
        return (
          <Button
            variant="link"
            size="sm"
            className={cn("h-auto max-w-full justify-start p-0 text-left font-mono text-caption whitespace-normal [overflow-wrap:anywhere]", quiet(row.original) && !row.original.outcome ? "text-muted-foreground" : "text-link")}
            title="Filter by this user"
            onClick={(e) => { e.stopPropagation(); cells.onUser(name); }}
          >
            {name}
          </Button>
        );
      },
    },
    {
      id: "type",
      header: plain("Type"),
      cell: ({ row }) => <span className="font-mono text-caption whitespace-normal text-muted-foreground [overflow-wrap:anywhere]">{rowType(row.original)}</span>,
    },
    {
      id: "effect",
      header: plain(OUTCOME_COLUMN),
      cell: ({ row }) => {
        const r = row.original;
        if (r.sentinel) return <Chip tone={sevTone(r.severity)}>{r.severity}</Chip>;
        // A call's end shows how the call ended, with the wait beside it and
        // last the HTTP status of the answer.
        if (r.outcome) {
          return (
            <span className="flex flex-wrap items-center gap-1">
              <Chip tone={callOutcomeTone(r.outcome)} className="min-w-15 whitespace-normal" data-call-outcome={r.outcome}>{callOutcomeWord(r.outcome)}</Chip>
              {r.duration && <Pill data-duration>{r.duration}</Pill>}
              {r.httpStatus && <Pill data-http-status>{httpPill(r.httpStatus)}</Pill>}
            </span>
          );
        }
        const outcome = effectOutcome(r.effect);
        // The chip may wrap, so "needs approval" stays inside its column.
        const chip = outcome && <OutcomeChip outcome={outcome} className="min-w-15 whitespace-normal" />;
        // An allow row that took over the ok end of its call shows the wait and the end's HTTP status beside its chip.
        if (chip && r.end?.duration) {
          return (
            <span className="flex flex-wrap items-center gap-1">
              {chip}
              <Pill data-duration>{r.end.duration}</Pill>
              {r.end.httpStatus && <Pill data-http-status>{httpPill(r.end.httpStatus)}</Pill>}
            </span>
          );
        }
        if (chip) return chip;
        // A record that decided nothing shows how it went, and an empty cell when it carries no outcome.
        if (!r.effect) {
          const state = recordOutcome(r);
          if (!state) return null;
          if (state.tone === "plain") return <span className="text-muted-foreground">{state.word}</span>;
          return <Chip tone={state.tone} className="min-w-15 whitespace-normal">{state.word}</Chip>;
        }
        const tone = effectTone(r.effect);
        if (tone === "plain") return <span className="text-muted-foreground">{effectWord(r.effect)}</span>;
        return <Chip tone={tone} className="min-w-15 whitespace-normal">{effectWord(r.effect)}</Chip>;
      },
    },
    {
      id: "what",
      header: plain("Action"),
      cell: ({ row }) => {
        const r = row.original;
        return (
          <div className={cn("max-w-[46ch] whitespace-normal [overflow-wrap:anywhere]", quiet(r) ? "text-muted-foreground" : !r.sentinel && "font-semibold text-foreground")}>
            {r.sentinel ? (
              <>
                <b className="font-mono font-semibold text-foreground">{r.detector}</b>{" "}
                <span className="text-muted-foreground">{sentinelWhat(r.evidence)}</span>
              </>
            ) : (
              r.command ? <CommandLine tool={r.tool} command={r.command} cut={r.commandCut} /> : (
                <>
                  {/* An object listing names the server it read, so its listing tool is left out. */}
                  {r.tool && r.data.action !== "apps.objects.list" && <span className="font-mono text-caption font-normal text-muted-foreground">{r.tool + " "}</span>}
                  {rowLabel(r)}
                  <ActionNames row={r} />
                </>
              )
            )}
            {r.foldN && (
              <Button
                variant="link"
                size="sm"
                className="ml-1.5 h-auto p-0 align-baseline text-caption text-link"
                onClick={(e) => { e.stopPropagation(); cells.onFold(r.seq); }}
              >
                {r.foldOpen ? "Hide" : r.foldN + " identical · Show"}
              </Button>
            )}
          </div>
        );
      },
    },
    {
      id: "reason",
      header: plain("Reason"),
      cell: ({ row }) => {
        const r = row.original;
        const critical = r.sentinel && r.severity === "critical" && !!r.session;
        return (
          <div className="max-w-[44ch] whitespace-normal text-muted-foreground [overflow-wrap:anywhere]">
            {shownReason(r)}
            {r.errorClass && <Tag data-error-class>{errorClassWord(r.errorClass)}</Tag>}
            {critical && (cells.revoked.has(r.session)
              ? <Chip tone="danger" className="ml-1.5">session revoked</Chip>
              : (
                <Button
                  variant="outline"
                  size="sm"
                  className="ml-1.5 border-danger/40 text-danger hover:bg-danger-bg"
                  onClick={(e) => { e.stopPropagation(); cells.onRevoke(r); }}
                >
                  Revoke session
                </Button>
              ))}
          </div>
        );
      },
    },
  ];
}

const denied = (r: Row) => r.effect === "deny" || r.effect === "denied";

// A deny and a critical sentinel wear the danger edge, so a refusal is
// found by shape as well as by hue.
const rowEdge = (r: Row) => (denied(r) || (r.sentinel && r.severity === "critical") ? "border-l-[3px] border-l-danger" : "");

// A denied row is tinted as well. The fill names the stripe and the hover
// too, so the tint holds on an even row and under the pointer.
const DENIED_FILL = "bg-danger-bg even:bg-danger-bg hover:bg-danger/20";

// A row of the batch being revealed fades in, unless the person asked for
// reduced motion.
const ENTER = "motion-safe:animate-in motion-safe:fade-in";

// still says the person asked the system for reduced motion.
const still = () => window.matchMedia("(prefers-reduced-motion: reduce)").matches;

type Preset = { user?: string; session?: string; q?: string; seq?: number };

type Props = {
  // preset opens the screen on one subject, for the doors on the Sessions
  // and Users screens, or on one record by seq, for the Overview's stopped
  // calls: as a prop from the address, or through the hand-off box when a
  // sheet sends the person here.
  preset?: Preset;
};

// Audit is the chain screen: the live tail with its check, the lens, the
// server search, and the record sheet.
export function Audit({ preset }: Props) {
  const [seed] = React.useState<Preset>(() => preset || take<Preset>("audit") || {});
  const [lens, setLens] = React.useState("all");
  const [effect, setEffect] = React.useState("");
  const [typed, setTyped] = React.useState(seed.q || seed.session || "");
  const [q, setQ] = React.useState(typed.trim());
  const [user, setUser] = React.useState<PickedUser | null>(seed.user ? { id: seed.user, username: seed.user } : null);
  const [tail, drawTail] = React.useState<Tail>(NO_TAIL);
  const [hits, setHits] = React.useState<Hits>(NO_HITS);
  const [open, setOpen] = React.useState<Record<number, boolean>>({});
  const [record, setRecord] = React.useState<Row | null>(null);
  const [ask, setAsk] = React.useState<Row | null>(null);
  const [revoked, setRevoked] = React.useState<Set<string>>(new Set());
  const [refusal, setRefusal] = React.useState<string | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [older, setOlder] = React.useState(false);
  const [nonce, setNonce] = React.useState(0);

  // seen is the newest seq on screen. A tail batch is checked and counted
  // when it lands, and its rows then come on screen a few at a time.
  // entered is where that batch began, so its rows alone fade in.
  const [seen, setSeen] = React.useState(0);
  const [entered, setEntered] = React.useState(0);

  const searching = !!(q || effect || user);
  // tailRef is the tail itself, and the state only draws it. Every change is
  // computed from the ref and written back at once, so a read that starts
  // before React has drawn the last change still reads from where it ended.
  const tailRef = React.useRef(tail);
  const setTail = React.useCallback((next: Tail | ((t: Tail) => Tail)) => {
    tailRef.current = typeof next === "function" ? next(tailRef.current) : next;
    drawTail(tailRef.current);
  }, []);
  const seenRef = React.useRef(seen);
  seenRef.current = seen;
  const pace = React.useRef<ReturnType<typeof setInterval> | undefined>(undefined);
  const reading = React.useRef(false);
  // A read that finds nothing new changes no state, so the table is not
  // drawn again every second. The time of the last successful read, which
  // the unreachable banner quotes, lives here instead.
  const tailReadAt = React.useRef<Date | null>(null);
  const hitsReadAt = React.useRef<Date | null>(null);

  const fail = React.useCallback((e: unknown, subject: string, where: "tail" | "hits") => {
    const err = e as ApiError;
    if (err.status === 401) return;
    const sentence = readFailed(subject, err);
    if (where === "tail") setTail((t) => ({ ...t, problem: sentence }));
    else setHits((h) => ({ ...h, problem: sentence }));
  }, [setTail]);

  // reveal moves the screen from the record it shows up to seq to. Paced,
  // it walks there in equal steps whose last one lands before the next
  // tail read, so a batch never waits behind another. Otherwise, and under
  // reduced motion, every record is on screen at once.
  const reveal = React.useCallback((to: number, paced: boolean) => {
    clearInterval(pace.current);
    let at = seenRef.current;
    if (!paced || to <= at || still()) {
      setEntered(to);
      setSeen(to);
      return;
    }
    setEntered(at);
    const steps = Math.min(to - at, REVEAL_STEPS);
    const stride = Math.ceil((to - at) / steps);
    const step = () => {
      at = Math.min(to, at + stride);
      setSeen(at);
      if (at >= to) clearInterval(pace.current);
    };
    step();
    if (at < to) pace.current = setInterval(step, TAIL_MS / steps);
  }, []);

  React.useEffect(() => () => clearInterval(pace.current), []);

  // The first window is read newest first and turned around, because the
  // chain is only checkable in the order it was written.
  const bootstrap = React.useCallback(async () => {
    try {
      const batch = await listAudit(query({ order: "desc", limit: TAIL_WINDOW }));
      const rows = (batch || []).slice().reverse();
      const broken = await checked(rows, null);
      let head = rows.length ? rows[rows.length - 1].seq : 0;
      try {
        const answer = await overview();
        if (answer && answer.audit && answer.audit.head_seq) head = answer.audit.head_seq;
      } catch {
        // The head count falls back to the newest record this window holds.
      }
      tailReadAt.current = new Date();
      setTail({ rows, head, broken, lastRead: tailReadAt.current, problem: null });
      reveal(rows.length ? rows[rows.length - 1].seq : 0, false);
    } catch (e) {
      fail(e, "The audit chain", "tail");
    }
  }, [fail, reveal]);

  // A tick reads what landed after the newest record held and checks that
  // it links to it, so an altered record shows up as the tail arrives. The
  // check runs on the whole batch before any of it is revealed, and a batch
  // that fails it is shown at once beside the alert. A tick that finds the
  // read before it still unanswered does nothing, so no record lands twice.
  const poll = React.useCallback(async () => {
    const cur = tailRef.current;
    if (reading.current || !cur.rows.length || cur.broken) return;
    const newest = cur.rows[cur.rows.length - 1];
    reading.current = true;
    try {
      const batch = await listAudit(query({ after: newest.seq, limit: TAIL_TICK }));
      const fresh = batch || [];
      tailReadAt.current = new Date();
      if (!fresh.length) {
        if (cur.problem) setTail((t) => ({ ...t, problem: null }));
        return;
      }
      const broken = await checked(fresh, newest.hash || "");
      // A Reload while this read was out may already hold some of it, so
      // only the records past the newest one held are added.
      setTail((t) => ({
        ...t,
        rows: t.rows.concat(fresh.filter((r) => !t.rows.length || r.seq > t.rows[t.rows.length - 1].seq)).slice(-TAIL_KEEP),
        head: Math.max(t.head, fresh[fresh.length - 1].seq),
        broken: t.broken || broken,
        lastRead: new Date(),
        problem: null,
      }));
      reveal(fresh[fresh.length - 1].seq, !broken);
    } catch (e) {
      fail(e, "The audit chain", "tail");
    } finally {
      reading.current = false;
    }
  }, [fail, reveal]);

  React.useEffect(() => { void bootstrap(); }, [bootstrap, nonce]);

  React.useEffect(() => {
    if (searching) return;
    const t = setInterval(() => { if (!document.hidden) void poll(); }, TAIL_MS);
    return () => clearInterval(t);
  }, [searching, poll]);

  // The server search reads the whole chain, so its answer is not
  // contiguous and is never re-hashed. The tail underneath stays warm.
  React.useEffect(() => {
    if (!searching) { setHits(NO_HITS); return; }
    let alive = true;
    const read = async () => {
      try {
        const page = await listAuditPage(query({ order: "desc", limit: TAIL_WINDOW, q, effect, user: user?.username, type: oneType(lens) }));
        if (!alive) return;
        const rows = page.rows || [];
        hitsReadAt.current = new Date();
        // An answer that matches the one on screen keeps the same state, so
        // the repeat read every three seconds draws nothing.
        setHits((h) => (h.lastRead && !h.problem && h.cut === page.cut && sameRecords(h.rows, rows) ? h : { rows, cut: page.cut, lastRead: hitsReadAt.current, problem: null }));
      } catch (e) {
        if (alive) fail(e, "The search", "hits");
      }
    };
    void read();
    const t = setInterval(() => { if (!document.hidden) void read(); }, SEARCH_MS);
    return () => { alive = false; clearInterval(t); };
  }, [searching, q, effect, user, lens, nonce, fail]);

  React.useEffect(() => {
    const t = setTimeout(() => setQ(typed.trim()), 300);
    return () => clearTimeout(t);
  }, [typed]);

  // A preset seq opens that one record in the sheet. It is read on its own,
  // because it may sit before the window the tail loads.
  React.useEffect(() => {
    const seq = seed.seq;
    if (!seq) return;
    let alive = true;
    listAudit(query({ after: seq - 1, limit: 1 })).then((batch) => {
      if (!alive) return;
      const hit = (batch || []).find((r) => r.seq === seq);
      if (hit) setRecord(ceRow(hit));
      else notify.failed(recordMissing(seq));
    }, (e) => {
      if (alive && (e as ApiError).status !== 401) notify.failed(readFailed("Record " + seq, e as ApiError));
    });
    return () => { alive = false; };
  }, [seed.seq]);

  const loadOlder = async () => {
    const cur = tailRef.current;
    if (older || !cur.rows.length || cur.rows[0].seq <= 1) return;
    setOlder(true);
    const oldest = cur.rows[0];
    // The window ends right before the oldest record held and starts no
    // earlier than seq 1, so it never holds a record already on screen. A
    // page the server cut at its size bound ends early, so the read goes on
    // from the last record it got until the window is whole or a page
    // brings nothing before its end.
    const limit = Math.min(TAIL_WINDOW, oldest.seq - 1);
    const end = oldest.seq - 1;
    try {
      const rows: AuditRow[] = [];
      let after = end - limit;
      for (;;) {
        const page = ((await listAudit(query({ after, limit: end - after }))) || []).filter((r) => r.seq <= end);
        if (!page.length) break;
        rows.push(...page);
        after = page[page.length - 1].seq;
        if (after >= end) break;
      }
      let broken = await checked(rows, null);
      // The older window is contiguous with itself. Its join to the window
      // already held is the last hash against the oldest record's link.
      if (!broken && canHash && rows.length && oldest.prevHash && rows[rows.length - 1].hash !== oldest.prevHash) broken = oldest.seq;
      tailReadAt.current = new Date();
      // A tail read that trimmed the oldest records while this one was out
      // would leave a gap, so the window joins only the record it was read
      // against.
      setTail((t) => (t.rows.length && t.rows[0].seq === oldest.seq
        ? { ...t, rows: rows.concat(t.rows), broken: t.broken || broken, lastRead: tailReadAt.current, problem: null }
        : t));
    } catch (e) {
      fail(e, "The older records", "tail");
    } finally {
      setOlder(false);
    }
  };

  const revoke = async (row: Row) => {
    setBusy(true);
    setRefusal(null);
    try {
      await revokeSession(row.session);
      setRevoked((s) => new Set(s).add(row.session));
      notify.ok(revokedWords(row.session));
      setAsk(null);
    } catch (e) {
      const err = e as ApiError;
      if (err.status !== 401) {
        setRefusal(refused(err));
        notify.failed(refused(err));
      }
    } finally {
      setBusy(false);
    }
  };

  // The table draws a row again only when its row object changes, so a
  // record already on screen keeps the row built for it, and a fold head
  // whose run did not move keeps its object too.
  const built = React.useRef(new Map<number, { src: AuditRow; row: Row }>());
  const heads = React.useRef(new Map<number, { base: Row | undefined; head: Row }>());
  const base = React.useMemo(() => {
    const next = new Map<number, { src: AuditRow; row: Row }>();
    const out = (searching ? hits.rows : tail.rows.slice().reverse()).map((src) => {
      const was = built.current.get(src.seq);
      const row = was && sameRecord(was.src, src) ? was.row : ceRow(src);
      next.set(src.seq, { src, row });
      return row;
    });
    built.current = next;
    return out;
  }, [searching, hits.rows, tail.rows]);
  const shown = React.useMemo(() => base.filter((r) => typeMatches(r.type, lens)), [base, lens]);
  // The table holds back the tail records the reveal has not reached. The
  // counts of loaded records and the export read every loaded one. An allow
  // row that took over the same end keeps its object.
  const takers = React.useRef(new Map<number, { base: Row | undefined; row: Row }>());
  const joined = React.useMemo(() => {
    const next = new Map<number, { base: Row | undefined; row: Row }>();
    const out = joinCallEnds(searching ? shown : shown.filter((r) => r.seq <= seen)).map((r) => {
      if (!r.end) return r;
      const base = built.current.get(r.seq)?.row;
      const was = takers.current.get(r.seq);
      const row = was && was.base === base && was.row.end === r.end ? was.row : r;
      next.set(r.seq, { base, row });
      return row;
    });
    takers.current = next;
    return out;
  }, [shown, searching, seen]);
  const folded = React.useMemo(() => {
    const next = new Map<number, { base: Row | undefined; head: Row }>();
    const out = foldAdjacent(joined, open).map((r) => {
      if (!r.foldN) return r;
      const base = built.current.get(r.seq)?.row;
      const was = heads.current.get(r.seq);
      const head = was && was.base === base && was.head.end === r.end && was.head.foldN === r.foldN && was.head.foldOpen === r.foldOpen && was.head.foldEnd === r.foldEnd ? was.head : r;
      next.set(r.seq, { base, head });
      return head;
    });
    heads.current = next;
    return out;
  }, [joined, open]);

  // Every callback here only sets state, so the columns are rebuilt when
  // the revoked set or the time zone moves and at no other time. The zone
  // is read by absTime inside the Time cell, so it is listed here to make a
  // switch draw every row again.
  const zone = useTimeZone();
  const columns = React.useMemo(() => columnsOf({
    onUser: (username) => setUser({ id: username, username }),
    onFold: (seq) => setOpen((o) => ({ ...o, [seq]: !o[seq] })),
    onRevoke: (row) => { setRefusal(null); setAsk(row); },
    revoked,
  }), [revoked, zone]);

  const status: { tone: "ok" | "unknown"; word: string; text: string; tip: string } | null = searching
    ? { tone: "unknown", word: SEARCH_WORD, text: searchLine(q, effect, user?.username || "", hits.cut || hits.rows.length >= TAIL_WINDOW ? hits.rows.length : 0), tip: SEARCH_TIP }
    : !tail.lastRead
      ? { tone: "unknown", word: tail.problem ? UNREAD_WORD : CHECKING_WORD, text: tail.problem ? UNREAD_TEXT : CHECKING_TEXT, tip: "" }
      : !canHash
      ? { tone: "unknown", word: UNVERIFIED_WORD, text: CHAIN_UNVERIFIED, tip: "" }
      : tail.broken
        ? null
        : { tone: "ok", word: CHAIN_WORD, text: chainVerified(tail.head), tip: CHAIN_TIP };
  const problem = searching ? hits.problem : tail.problem;
  const lastRead = searching ? hits.lastRead : tail.lastRead;
  const readAt = searching ? hitsReadAt.current : tailReadAt.current;
  const note = noteOf(lens);
  // rowLook is a row's edge, tint and enter transition. The open row keeps
  // the fill of the selected state, so it is not tinted.
  const rowLook = (r: Row) => cn(rowEdge(r), denied(r) && record?.seq !== r.seq && DENIED_FILL, !searching && r.seq > entered && ENTER);

  return (
    <>
      <PageHead
        label={route.label}
        description={route.description}
        actions={
          <>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline" size="sm"><DownloadIcon /> Export loaded rows</Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => downloadText("straza-audit.csv", csvOf(shown), "text/csv")}>CSV</DropdownMenuItem>
                <DropdownMenuItem onSelect={() => downloadText("straza-audit.jsonl", jsonlOf(shown), "application/x-ndjson")}>JSONL</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
            <Button variant="ghost" size="sm" onClick={() => setNonce((n) => n + 1)} aria-label="Reload the chain">
              <RefreshCwIcon /> Reload
            </Button>
          </>
        }
      />
      <div className="flex flex-col gap-3 px-6 py-5">
        {!searching && tail.broken > 0 && (
          <div role="alert" className="border-l-[3px] border-danger bg-danger-bg px-4 py-3 text-dense leading-relaxed text-foreground">
            {chainBroken(tail.broken)}
          </div>
        )}
        {problem && <FetchError subject={route.label} detail={problem} lastRead={readAt} />}
        {status && <StatusLine tone={status.tone} word={status.word} text={status.text} tip={status.tip} />}

        <DataTable
          rows={folded}
          columns={columns}
          labels={LABEL}
          rowKey={(r) => String(r.seq)}
          rowName={(r) => String(r.seq)}
          dataAttr="data-seq"
          onOpen={(r) => setRecord(r)}
          openKey={record ? String(record.seq) : null}
          widths={WIDTHS}
          minWidth={FLOOR}
          rowClassName={rowLook}
          stableRows
          filterBar={
            <>
              <Select value={lens} onValueChange={setLens}>
                <SelectTrigger size="sm" aria-label={LENS_LABEL} className="h-9 min-w-44"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {LENSES.map((l) => <SelectItem key={l.key} value={l.key}>{l.label}</SelectItem>)}
                </SelectContent>
              </Select>
              <Segmented label={OUTCOME_COLUMN} value={effect} onChange={setEffect} options={EFFECTS.map((e) => ({ value: e.key, label: e.label }))} />
              <Input
                value={typed}
                onChange={(ev) => setTyped(ev.target.value)}
                aria-label="Search the chain"
                placeholder={SEARCH_PLACEHOLDER}
                className="h-9 w-full max-w-sm"
              />
              <UserPicker value={user} onChange={setUser} label="User" />
              {/* The lens note takes the whole last line of the filter row, so it sits under the controls and above the table. */}
              {note && <p className={cn(CAPS, "order-last w-full")}>{note}</p>}
            </>
          }
          count={(n) => (searching ? matchWords(n) : shownWords(n))}
          emptyText={!lastRead ? (problem ? EMPTY_UNREAD : EMPTY_LOADING) : searching ? EMPTY_SEARCH : base.length ? EMPTY_LENS : EMPTY_CHAIN}
          foot={searching || !tail.lastRead ? undefined : (
            <div className="flex flex-wrap items-center gap-3">
              {tail.rows.length > 0 && tail.rows[0].seq > 1 && (
                <Button variant="outline" size="sm" onClick={() => void loadOlder()}>
                  {older && <Loader2Icon className="animate-spin" />} Load older
                </Button>
              )}
              <span className={CAPS}>{loadedWords(tail.rows.length, tail.head)}</span>
            </div>
          )}
        />
      </div>

      {record && (
        <RecordSheet
          row={record}
          open={!!record}
          onOpenChange={(o) => { if (!o) setRecord(null); }}
          onRevoke={(r) => { setRefusal(null); setAsk(r); }}
          revoked={revoked.has(record.session)}
          verified={!searching && canHash && !!tail.lastRead && tail.broken === 0 && tail.rows.some((r) => r.seq === record.seq)}
          callRecord={record.call ? joined.find((r) => r.id === record.call) : undefined}
          onOpen={setRecord}
        />
      )}

      <AlertDialog open={!!ask} onOpenChange={(o) => { if (!o && !busy) setAsk(null); }}>
        <AlertDialogContent className="sm:max-w-[560px]">
          <AlertDialogHeader>
            <AlertDialogTitle>Revoke session?</AlertDialogTitle>
            <AlertDialogDescription>{ask ? revokeBody(ask.session) : ""}</AlertDialogDescription>
          </AlertDialogHeader>
          {refusal && <RefusedError subject="Revoke session" message={refusal} />}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>Cancel</AlertDialogCancel>
            <AlertDialogAction
              className={DANGER_FILL}
              onClick={(e) => { e.preventDefault(); if (ask) void revoke(ask); }}
            >
              {busy && <Loader2Icon className="animate-spin" />} Revoke session
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}
