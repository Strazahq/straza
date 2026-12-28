import * as React from "react";
import type { ColumnDef } from "@tanstack/react-table";
import { CircleCheckIcon, HourglassIcon, Loader2Icon, TriangleAlertIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { ApprovalDialog, type BeforeSetup, type DoorOpener, consoleDoors } from "@/components/approval-dialog";
import { RoleChip } from "@/components/status-badge";
import { DataTable, plain } from "@/components/data-table";
import { EmptyState } from "@/components/empty-state";
import { FetchError } from "@/components/error-state";
import { Chip, Tag } from "@/components/chip";
import { KIND_ICON } from "@/components/kind-icon";
import { Segmented } from "@/components/segmented";
import { type ApiError, type ApprovalRow, type Page, type RoleRow, decideApproval, getApproval, listApprovals, listRoles, pageApprovals } from "@/lib/api";
import { type Call, type Phase, type Seat, callOf, decidersOf, holdShare, kindOf, phaseOf, shortID, stuck, timeLeft } from "@/lib/approval-model";
import {
  DECIDES_HELP,
  EMPTY_DECIDED_TITLE,
  EMPTY_SEARCH,
  EMPTY_WAITING_TITLE,
  FILTERS,
  FILTER_LABEL,
  type Filter,
  KIND_WORD,
  LOAD_MORE,
  NOBODY_CAN,
  NOBODY_HOLDS,
  NOT_LISTED,
  OPEN_SELF_SERVICE,
  OWN_REQUEST,
  PHASE_WORD,
  READING_REQUESTS,
  REQUEST_COLUMN,
  REVIEW,
  SEARCH_LABEL,
  SEARCH_REQUESTS,
  SELF_SERVICE_PAGE,
  SUBJECT_REQUEST,
  SUBJECT_REQUESTS,
  type Verdict,
  YOURS,
  YOU_SPONSOR,
  askVerb,
  atZero,
  decidedCount,
  deciderWhy,
  deciderWords,
  decidesWord,
  loadedLine,
  phaseTone,
  requestName,
  requestsCount,
  reviewAction,
  ON_SERVER,
  runsWhere,
  runsWhereAlone,
  sponsoredWords,
  stateLine,
  waitingCount,
} from "@/lib/approval-words";
import { usePagedList } from "@/lib/paged";
import { readFailed } from "@/lib/say";
import { absTime, agoWord } from "@/lib/words";
import { cn } from "@/lib/utils";

// RequestsTab is the queue of requests, waiting or decided, that the
// Approvals area and the self-service page share: the reads, the search, the
// filter and the request dialog. The console's rows are drawn here. A row
// opens the dialog, and so does its Review, since the dialog is the one place
// a request is decided. Below the sm breakpoint each request is a card. The
// self-service page draws its own rows.

const POLL_MS = 5000;
const TICK_MS = 1000;
// The widths leave the Call column the rest of the page: 163 px on a
// 1280 px page and more on a wider one. The table's floor keeps that column
// from collapsing on a narrower page, where the table scrolls instead.
const WIDTHS: Record<string, string> = { asked: "80px", who: "208px", decides: "192px", state: "207px", act: "160px" };
const FLOOR = "992px";
const LABELS: Record<string, string> = {
  asked: REQUEST_COLUMN.asked,
  who: REQUEST_COLUMN.who,
  call: REQUEST_COLUMN.call,
  decides: REQUEST_COLUMN.decides,
  state: REQUEST_COLUMN.state,
};
// NARROW is the window under Tailwind's sm breakpoint, where a request draws
// as a card instead of a table row.
const NARROW = "(max-width: 39.98rem)";

// RequestsSource is where the queue's rows come from, what a decision does
// with one, and which console areas the dialog may open. The Approvals
// area names none and the admin calls below stand; the self-service page
// hands in the approver lane, whose rows are one person's and whose
// decisions are signed by the browser.
export type RequestsSource = {
  // waiting answers the rows that wait, in one read.
  waiting: () => Promise<ApprovalRow[]>;
  // page answers one page of the decided rows for usePagedList's read.
  page: (q: string) => Promise<Page<ApprovalRow>>;
  // decide records the verdict on a row and answers the fresh record.
  decide: (row: ApprovalRow, verdict: Verdict, reason: string) => Promise<ApprovalRow>;
  // get re-reads one row after a 409, or null when the lane cannot.
  get: ((id: string) => Promise<ApprovalRow | null>) | null;
  // roles answers the roles list for the stuck mark, or null to skip it.
  roles: (() => Promise<RoleRow[]>) | null;
  // doors opens a console area for a fact of the dialog, or null to hide
  // every door.
  doors: DoorOpener | null;
  // wake subscribes the queue's own re-read to the lane's live signals and
  // answers the unsubscribe, or null where the poll is the only signal.
  wake: ((refetch: () => void) => () => void) | null;
  // words are the page's own words for a failed read, or null for the
  // console's. A lane with words of its own throws each failed read as a
  // whole sentence, which shows as one plain banner and is never wrapped in
  // the console's failed-read sentence.
  words: { lastRead: (at: string) => string } | null;
};

// adminSource is the Approvals area's own lane, the calls this tab has
// always made.
export const adminSource: RequestsSource = {
  waiting: async () => (await listApprovals("pending")).approvals || [],
  page: pageApprovals,
  decide: async (row, verdict, reason) => (await decideApproval(row.id, verdict, reason)).approval,
  get: async (id) => (await getApproval(id)).approval,
  roles: listRoles,
  doors: consoleDoors,
  wake: null,
  words: null,
};

// Drawn is what a page that draws the requests itself is handed: the filter
// and the search as one bar, the rows of each part as the search leaves them,
// or null for a part the filter hides, whether a search is on, the button
// that loads older decided requests, and what opens a request.
export type Drawn = {
  bar: React.ReactNode;
  waiting: ApprovalRow[] | null;
  decided: ApprovalRow[] | null;
  searching: boolean;
  more: React.ReactNode;
  open: (row: ApprovalRow) => void;
};

export type RequestsProps = {
  seat: Seat;
  // source is the lane behind the queue; the admin calls stand where a
  // caller names none.
  source?: RequestsSource;
  // isMine says whether the seat may decide a record, the page's reading of
  // the server's rule; the buttons render only where it answers true.
  isMine: (r: ApprovalRow) => boolean;
  // needsDevice says a record is the seat's own and this lane cannot sign
  // it, so the buttons give way to the door to the page that signs. A lane
  // that signs names none.
  needsDevice?: (r: ApprovalRow) => boolean;
  // openID is a request named in the address; its sheet opens once the
  // list holds the row, and again each time the address names another one.
  // One that no list holds is read on its own, and a sentence over the list
  // says when it cannot be opened.
  openID?: string;
  // onClose tells the page the request dialog closed, so an address that
  // names the request can let it go.
  onClose?: () => void;
  // beforeSetup is the page's hook while no device of the reader is set up:
  // the dialog offers the setup, and only the waiting requests are listed,
  // with no filter.
  beforeSetup?: BeforeSetup;
  // onChanged tells the page a decision landed, so the counts re-read.
  onChanged: () => void;
  // draw draws the requests in place of the console's table and cards.
  draw?: (d: Drawn) => React.ReactNode;
};

// WhereChip names where the call goes: a server, or the hook's shell,
// files or network, each as a tag. Where the call runs sits on the
// tooltip, since the chip is the only place a row says it.
function WhereChip({ where, kind, runs }: { where: string; kind: Call["whereKind"]; runs: string }) {
  if (!where) return null;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="cursor-default" data-where={where}>
          {kind === "server"
            ? <Tag icon={KIND_ICON.server} className="mr-1">{where}</Tag>
            : <RoleChip name={where} />}
        </span>
      </TooltipTrigger>
      <TooltipContent>{runs}</TooltipContent>
    </Tooltip>
  );
}

// Stamp is a time the operator way: the relative reading, in days once it
// is older than a day, the absolute stamp with its zone on hover.
function Stamp({ iso }: { iso: string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="cursor-default tabular-nums text-text-2">{agoWord(iso)}</span>
      </TooltipTrigger>
      <TooltipContent>{absTime(iso)}</TooltipContent>
    </Tooltip>
  );
}

// Drain is the thin bar that drains with the time left. It repeats the time
// beside it, so it is hidden from assistive technology, and it steps with
// the queue's clock.
function Drain({ share }: { share: number }) {
  return (
    <span className="block h-1 overflow-hidden rounded-pill bg-border" aria-hidden="true" data-drain>
      <span className="block h-full bg-warn" style={{ width: share + "%" }} />
    </span>
  );
}

// useNarrow says whether the window is under the sm breakpoint, and follows
// the window as it changes.
function useNarrow(): boolean {
  const [narrow, setNarrow] = React.useState(() => window.matchMedia(NARROW).matches);
  React.useEffect(() => {
    const mq = window.matchMedia(NARROW);
    const on = () => setNarrow(mq.matches);
    on();
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return narrow;
}

// matches reads a search the way the table's filter does, over the values
// of the console's columns, so a card finds what a row finds.
function matches(r: ApprovalRow, search: string): boolean {
  const q = search.toLowerCase();
  const c = callOf(r.summary);
  const d = decidersOf(r);
  return [r.createdAt, r.username || r.user, c.where + " " + c.call, [...d.users, ...d.roles, r.rule, r.set].join(" "), PHASE_WORD[phaseOf(r)]]
    .some((v) => v.toLowerCase().includes(q));
}

export function RequestsTab({ seat, source = adminSource, isMine, needsDevice, openID, onClose, beforeSetup, onChanged, draw }: RequestsProps) {
  const [waiting, setWaiting] = React.useState<ApprovalRow[] | null>(null);
  const [lastRead, setLastRead] = React.useState<Date | null>(null);
  const [problem, setProblem] = React.useState<string | null>(null);
  // pageWhy is the lane's own sentence of the last failed history read, for
  // a lane with words of its own.
  const [pageWhy, setPageWhy] = React.useState<string | null>(null);
  const [holders, setHolders] = React.useState<Record<string, number>>({});
  // fresh holds the records a decision handed back, so a decided row reads
  // as decided before either list is read again.
  const [fresh, setFresh] = React.useState<Record<string, ApprovalRow>>({});
  const [filter, setFilter] = React.useState<Filter>(openID || draw ? "all" : "waiting");
  // view is the filter the list follows. Before setup no decided request is
  // read, so it is Waiting alone.
  const view: Filter = beforeSetup ? "waiting" : filter;
  const [search, setSearch] = React.useState("");
  const [openRow, setOpenRow] = React.useState<ApprovalRow | null>(null);
  const [now, setNow] = React.useState(() => Date.now());
  const narrow = useNarrow();
  const words = source.words;

  const readRoles = React.useCallback(() => {
    // A lane with no roles read marks no row as stuck, and so does a failed
    // one; neither breaks anything else.
    if (!source.roles) return;
    void source.roles().then(
      (rows) => setHolders(Object.fromEntries((rows || []).map((r) => [r.name, r.holder_count || 0]))),
      () => undefined,
    );
  }, [source]);

  // A lane that cannot read who holds a role knows nothing about it, and
  // "nobody can decide this" is a claim, never a guess: without the read no
  // row is marked.
  const isStuck = React.useCallback((r: ApprovalRow) => !!source.roles && stuck(r, holders), [source.roles, holders]);

  const readWaiting = React.useCallback(async () => {
    try {
      const rows = await source.waiting();
      setWaiting(rows);
      setLastRead(new Date());
      setProblem(null);
      // Who holds an approver role is the one read the stuck mark needs,
      // so it rides the polls that carry a role-routed row and no others.
      if (rows.some((r) => decidersOf(r).kind === "role")) readRoles();
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      setProblem(source.words ? err.message : readFailed(SUBJECT_REQUESTS, err));
    }
  }, [source, readRoles]);

  React.useEffect(() => { readRoles(); }, [readRoles]);

  React.useEffect(() => {
    void readWaiting();
    const t = setInterval(() => { if (document.visibilityState !== "hidden") void readWaiting(); }, POLL_MS);
    return () => clearInterval(t);
  }, [readWaiting]);

  // One clock for the whole tab, so every waiting row counts down on the
  // same second and no row carries a timer of its own.
  React.useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(t);
  }, []);

  // A lane with live signals of its own re-reads through the same call the
  // poll makes, so a relayed push lands as rows without a reload.
  React.useEffect(() => (source.wake ? source.wake(() => { void readWaiting(); }) : undefined), [source, readWaiting]);

  // The paged list words its own failure through the console's sentence,
  // so the lane's sentence is kept here for a lane with words of its own.
  const readPage = React.useCallback(async (q: string) => {
    try {
      return await source.page(q);
    } catch (e) {
      setPageWhy((e as Error).message);
      throw e;
    }
  }, [source]);

  const { state, busy, reload, loadMore } = usePagedList<ApprovalRow>({
    read: readPage,
    subject: SUBJECT_REQUESTS,
    params: { state: "all" },
    sorting: null,
    limit: 100,
    pollMs: POLL_MS,
  });

  // A record a decision handed back replaces the stored one until a read
  // catches up with it.
  const fix = React.useCallback((r: ApprovalRow) => {
    const f = fresh[r.id];
    return f && r.state === "pending" ? f : r;
  }, [fresh]);

  const pending = (waiting || []).map(fix).filter((r) => r.state === "pending").sort((a, b) => Date.parse(a.expiresAt) - Date.parse(b.expiresAt));
  const paged = state.kind === "ready" ? state.rows.map(fix) : [];
  const decided = paged.filter((r) => r.state !== "pending");
  const held = new Set(pending.map((r) => r.id));
  const rows = view === "waiting" ? pending : view === "decided" ? decided : [...pending, ...paged.filter((r) => !held.has(r.id))];
  const mineCount = pending.filter((r) => isMine(r)).length;
  const more = state.kind === "ready" && state.more;

  // wanted is the request the address named, waiting for its row to load
  // under any filter. named is the last name the address gave, so each new
  // name opens its request once, and a name that is already open opens
  // nothing.
  const wanted = React.useRef(openID || "");
  const named = React.useRef(openID || "");
  // sought is the wanted request that was looked for past the lists, which
  // happens once for each name. unlisted is why it did not open: the empty
  // text when it was not found, or the sentence of a read that failed.
  const sought = React.useRef("");
  const [unlisted, setUnlisted] = React.useState<string | null>(null);
  React.useEffect(() => {
    if ((openID || "") !== named.current) {
      named.current = openID || "";
      wanted.current = openID && !(openRow && openRow.id === openID) ? openID : "";
      sought.current = "";
      setUnlisted(null);
    }
    const id = wanted.current;
    if (!id) return;
    // A row the person opened while the request was read stays open.
    const open = (r: ApprovalRow) => { wanted.current = ""; setUnlisted(null); setOpenRow((now) => (now === openRow ? r : now)); };
    const hit = [...pending, ...paged].find((r) => r.id === id);
    if (hit) { open(hit); return; }
    if (waiting === null || state.kind !== "ready" || sought.current === id) return;
    sought.current = id;
    // A lane with no read of one request reads its lists again, since the
    // address can name a request that is newer than the last read.
    const look = source.get ? source.get(id) : Promise.all([readWaiting(), reload()]).then(() => null);
    look.then(
      (r) => { if (wanted.current === id) { if (r) open(r); else setUnlisted(""); } },
      (e: ApiError) => { if (wanted.current === id && e.status !== 401) setUnlisted(e.status === 404 ? "" : readFailed(SUBJECT_REQUEST, e)); },
    );
  }, [pending, paged, openID, openRow, waiting, state, source, readWaiting, reload]);

  // openNow is the open request as last read, by a list or on its own, so
  // one that ended or was answered elsewhere reads so in its dialog.
  const openNow = openRow && (decided.find((r) => r.id === openRow.id) || fix(openRow));
  // reread reads the open request again, through the lists on a lane that
  // reads no request on its own.
  const reread = async (id: string) => {
    if (!source.get) { await Promise.all([readWaiting(), reload()]); return; }
    const r = await source.get(id).catch(() => null);
    if (r && r.state !== "pending") setFresh((f) => ({ ...f, [id]: r }));
  };
  // A request that left the waiting list can be older than the decided ones
  // that are listed, so its record says what came of it.
  React.useEffect(() => {
    if (source.get && waiting && openNow && openNow.state === "pending" && !waiting.some((r) => r.id === openNow.id)) void reread(openNow.id);
  }, [waiting]); // eslint-disable-line react-hooks/exhaustive-deps

  // A decision of ours closes the dialog from inside it. A decision someone
  // else made first hands its record back too, and the dialog stays open on
  // the answer that says so.
  const handleDecided = (row: ApprovalRow) => {
    setFresh((f) => ({ ...f, [row.id]: row }));
    void readWaiting();
    void reload();
    onChanged();
  };

  // lastCell is what ends a waiting row or card: Review where the seat may
  // decide, the door to the page that signs for the seat's own request, the
  // page's words before setup, or who decides.
  const lastCell = (r: ApprovalRow, card: boolean): React.ReactNode => {
    if (r.state !== "pending") return null;
    const side = card ? "text-left" : "text-right";
    if (isMine(r) && needsDevice && needsDevice(r)) {
      return (
        <span className={cn("block text-caption leading-snug whitespace-normal text-muted-foreground", side)} data-own-request>
          {OWN_REQUEST} <a href={SELF_SERVICE_PAGE} className="text-link underline-offset-4 hover:underline" onClick={(e) => e.stopPropagation()}>{OPEN_SELF_SERVICE}</a>
        </span>
      );
    }
    if (isMine(r)) {
      const review = <Button size="sm" className={card ? "h-11 w-full" : undefined} aria-label={reviewAction(r)} onClick={(e) => { e.stopPropagation(); setOpenRow(r); }}>{REVIEW}</Button>;
      return card ? review : <span className="flex justify-end">{review}</span>;
    }
    const d = decidersOf(r);
    const first = [...d.users, ...d.roles][0] || deciderWords(d);
    return <span className={cn("block text-caption text-muted-foreground", side)} data-decides>{isStuck(r) ? NOBODY_CAN : decidesWord(first)}</span>;
  };

  // sponsorWords is the muted part after the requester's name on the cards:
  // who sponsors it, when the record names one, "" otherwise.
  const sponsorWords = (r: ApprovalRow) => {
    const d = decidersOf(r);
    const sponsor = d.kind === "sponsor" || d.kind === "both" ? d.users[0] : "";
    return sponsor ? (sponsor === seat.user ? YOU_SPONSOR : sponsoredWords(sponsor)) : "";
  };

  // outcomeLine is a decided request's outcome: the phase word and the State
  // line.
  const outcomeLine = (r: ApprovalRow, phase: Phase) => (
    <div className="flex flex-col items-start gap-0.5 whitespace-normal">
      <Chip tone={phaseTone(phase)} data-phase={phase}>{PHASE_WORD[phase]}</Chip>
      <span className="text-caption leading-snug text-muted-foreground" data-state-line>{stateLine(r, phase, now)}</span>
    </div>
  );

  const asked: ColumnDef<ApprovalRow> = {
    id: "asked",
    accessorFn: (r) => r.createdAt,
    header: plain<ApprovalRow>(REQUEST_COLUMN.asked),
    cell: ({ row }) => <Stamp iso={row.original.createdAt} />,
  };
  const call: ColumnDef<ApprovalRow> = {
    id: "call",
    accessorFn: (r) => { const c = callOf(r.summary); return c.where + " " + c.call; },
    header: plain<ApprovalRow>(REQUEST_COLUMN.call),
    cell: ({ row }) => {
      const c = callOf(row.original.summary);
      return (
        <span className="flex flex-wrap items-center gap-1 whitespace-normal [overflow-wrap:anywhere]">
          <WhereChip where={c.where} kind={c.whereKind} runs={runsWhereAlone(row.original)} />
          <span className="font-mono">{c.call}</span>
        </span>
      );
    },
  };
  const columns: ColumnDef<ApprovalRow>[] = [
    asked,
    {
      id: "who",
      accessorFn: (r) => r.username || r.user,
      header: plain<ApprovalRow>(REQUEST_COLUMN.who),
      cell: ({ row }) => (
        <div className="min-w-0">
          <div className="whitespace-normal font-semibold text-foreground [overflow-wrap:anywhere]">{row.original.username || row.original.user}</div>
          <div className="truncate font-mono text-caption text-muted-foreground">{shortID(row.original.session)}</div>
        </div>
      ),
    },
    call,
    {
      id: "decides",
      accessorFn: (r) => { const d = decidersOf(r); return [...d.users, ...d.roles, r.rule, r.set].join(" "); },
      header: plain<ApprovalRow>(REQUEST_COLUMN.decides, DECIDES_HELP),
      cell: ({ row }) => {
        const r = row.original;
        const d = decidersOf(r);
        return (
          <div className="flex flex-col gap-0.5 whitespace-normal">
            <span className="flex flex-wrap items-center gap-1">
              <span className="text-foreground">{deciderWords(d)}</span>
              {r.state === "pending" && isMine(r) && <Chip tone="accent" data-yours={YOURS}>{YOURS}</Chip>}
              {isStuck(r) && <Chip tone="warn" data-stuck={NOBODY_HOLDS}>{NOBODY_HOLDS}</Chip>}
            </span>
            <span className="text-caption leading-snug text-muted-foreground">{deciderWhy(d, r.username || r.user)}</span>
          </div>
        );
      },
    },
    {
      id: "state",
      accessorFn: (r) => PHASE_WORD[phaseOf(r)],
      header: plain<ApprovalRow>(REQUEST_COLUMN.state),
      cell: ({ row }) => {
        const r = row.original;
        const phase = phaseOf(r, now);
        const waits = phase === "waiting";
        const hold = kindOf(r) === "hold";
        // A waiting row leads with its kind, since a hold blocks a call
        // right now and a ticket does not. A decided row leads with its
        // phase word.
        return (
          <div className="flex flex-col gap-0.5 whitespace-normal">
            <span className="flex flex-wrap items-center gap-1.5" data-phase={phase}>
              {waits
                ? <Chip tone={hold ? "warn" : "plain"} icon={KIND_ICON[kindOf(r)]} data-kind={kindOf(r)}>{KIND_WORD[kindOf(r)]}</Chip>
                : <Chip tone={phaseTone(phase)}>{PHASE_WORD[phase]}</Chip>}
              {waits && (
                <span className={cn("text-body leading-6 font-semibold tabular-nums", hold ? "text-warn" : "text-foreground")} data-left>
                  {timeLeft(r, now)}
                </span>
              )}
            </span>
            {waits && hold && (
              // The bar repeats the time left beside it, so it is hidden
              // from assistive technology. It steps with the tab's clock.
              <span className="my-0.5 block h-1 overflow-hidden rounded-pill bg-border" aria-hidden="true" data-drain>
                <span className="block h-full bg-warn" style={{ width: holdShare(r, now) + "%" }} />
              </span>
            )}
            <span className="text-caption leading-snug text-muted-foreground" data-state-line>{stateLine(r, phase, now)}</span>
          </div>
        );
      },
    },
    {
      id: "act",
      header: plain<ApprovalRow>(""),
      enableHiding: false,
      cell: ({ row }) => lastCell(row.original, false),
    },
  ];

  // card is one request on a narrow window, read top to bottom: who asked,
  // what it wants to run and where, the time left, then Review. A decided
  // request's card keeps who asked, the call and the outcome.
  const card = (r: ApprovalRow) => {
    const phase = phaseOf(r, now);
    const c = callOf(r.summary);
    const name = requestName(r);
    const open = () => setOpenRow(r);
    return (
      <div
        key={r.id}
        role="button"
        tabIndex={0}
        aria-label={"Open " + name}
        data-request={name}
        data-card
        className={cn("flex min-w-0 cursor-pointer flex-col gap-3 rounded-md border border-border bg-card p-4 text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50", openRow && openRow.id === r.id && "bg-accent-bg")}
        onClick={open}
        onKeyDown={(e) => { if (e.target === e.currentTarget && (e.key === "Enter" || e.key === " ")) { e.preventDefault(); open(); } }}
      >
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 font-mono font-semibold text-foreground [overflow-wrap:anywhere]">{r.username || r.user}</span>
          <span className="text-dense text-muted-foreground" data-card-meta>{[sponsorWords(r), agoWord(r.createdAt)].filter(Boolean).join(" · ")}</span>
        </div>
        {phase === "waiting" && <span className="-mb-2 text-body text-text-2" data-card-ask>{askVerb(r)}</span>}
        <span className="line-clamp-3 font-mono text-section break-all text-foreground" title={c.call} data-card-call>{c.call}</span>
        {phase === "waiting" ? (
          <>
            <span className="-mt-2 text-dense text-muted-foreground [overflow-wrap:anywhere]" data-card-where>{c.whereKind === "server" ? ON_SERVER + " " + c.where : [c.where, runsWhere(r)].filter(Boolean).join(", ")}</span>
            <div className="flex flex-col gap-1.5 rounded-md border border-warn bg-warn-bg px-3 py-2" data-card-time>
              <span className="flex items-center gap-2 text-body text-foreground">
                <HourglassIcon className="size-4 shrink-0 text-warn" aria-hidden="true" />
                <span>{timeLeft(r, now) + ", " + atZero(r)}</span>
              </span>
              <Drain share={holdShare(r, now)} />
            </div>
            {lastCell(r, true)}
          </>
        ) : outcomeLine(r, phase)}
      </div>
    );
  };

  const dialog = openRow && openNow && (
    <ApprovalDialog
      row={openNow}
      open
      onOpenChange={(o) => { if (!o) { setOpenRow(null); if (onClose) onClose(); } }}
      seat={seat}
      holders={holders}
      isMine={isMine(openRow)}
      needsDevice={!!needsDevice && needsDevice(openRow)}
      isStuck={isStuck(openRow)}
      decide={source.decide}
      get={source.get}
      onDecided={handleDecided}
      reread={() => void reread(openRow.id)}
      doors={source.doors}
      beforeSetup={beforeSetup}
    />
  );

  // banner is a failed read: the console's block with its subject, or on a
  // page with words of its own one plain banner with the lane's sentence and
  // the time of the last read that worked.
  const banner = (sentence: string, at: Date | null) => (words ? (
    <div role="alert" className="flex items-start gap-2.5 rounded-md border border-input bg-secondary px-3.5 py-2.5 text-dense leading-relaxed text-text-2" data-read-problem>
      <TriangleAlertIcon className="mt-1 size-4 shrink-0" aria-hidden="true" />
      <p className="m-0">{sentence}{at ? " " + words.lastRead(at.toLocaleTimeString([], { hour12: false })) : ""}</p>
    </div>
  ) : <FetchError subject={SUBJECT_REQUESTS} detail={sentence} lastRead={at} />);

  const filters = (
    <>
      {!beforeSetup && <Segmented label={FILTER_LABEL} value={filter} onChange={setFilter} options={FILTERS.map((f) => ({ value: f.key, label: f.label }))} />}
      <Input
        id="requests-search"
        value={search}
        onChange={(e) => setSearch(e.target.value)}
        placeholder={draw ? SEARCH_LABEL : SEARCH_REQUESTS}
        aria-label={SEARCH_LABEL}
        className="h-9 w-full max-w-sm"
      />
    </>
  );

  const count = (shown: number) => (view === "waiting" ? waitingCount(pending.length, mineCount) : view === "decided" ? decidedCount(decided.length) : requestsCount(shown));
  const searching = search.trim() !== "";

  if (waiting === null && problem) return banner(problem, null);
  if (waiting === null) return <p className="text-dense text-muted-foreground">{READING_REQUESTS}</p>;

  const pageProblem = state.kind === "error" ? state.message : state.kind === "ready" ? state.problem : null;
  const listProblem = problem || (pageProblem && words ? pageWhy || pageProblem : pageProblem);

  const table = (foot: React.ReactNode) => (
    <DataTable<ApprovalRow>
      rows={rows}
      columns={columns}
      labels={LABELS}
      rowKey={(r) => r.id}
      rowName={requestName}
      dataAttr="data-request"
      onOpen={setOpenRow}
      openKey={openRow ? openRow.id : null}
      emptyText={searching ? EMPTY_SEARCH : ""}
      widths={WIDTHS}
      minWidth={FLOOR}
      filterBar={filters}
      count={count}
      globalFilter={search}
      foot={foot}
    />
  );

  const older = more && (
    <Button variant="outline" size="sm" onClick={() => void loadMore()} disabled={busy}>
      {busy && <Loader2Icon className="animate-spin" />} {LOAD_MORE}
    </Button>
  );
  const foot = view === "waiting" ? undefined : (
    <div className="flex flex-wrap items-center justify-center gap-3">
      <span className="text-caption text-muted-foreground" data-loaded>{loadedLine(paged.length)}</span>
      {older}
    </div>
  );
  const find = (list: ApprovalRow[]) => list.filter((r) => matches(r, search));
  const found = narrow ? find(rows) : rows;

  return (
    <div className="flex flex-col gap-4">
      {listProblem && banner(listProblem, lastRead)}
      {unlisted && <FetchError subject={SUBJECT_REQUEST} detail={unlisted} />}
      {unlisted === "" && !listProblem && <p role="status" className="m-0 rounded-md border border-input bg-secondary px-3.5 py-2.5 text-body leading-snug text-foreground" data-not-listed>{NOT_LISTED}</p>}

      {draw ? draw({
        bar: <div className="flex flex-wrap items-center gap-2">{filters}</div>,
        waiting: view === "decided" ? null : find(pending),
        decided: view === "waiting" ? null : find(decided),
        searching,
        more: view === "waiting" ? null : older,
        open: setOpenRow,
      }) : rows.length === 0 && !searching ? (
        <>
          <div className="flex flex-wrap items-center gap-2">
            {filters}
            <span className="text-caption text-muted-foreground" data-row-count>{count(0)}</span>
          </div>
          <EmptyState icon={CircleCheckIcon} title={view === "decided" ? EMPTY_DECIDED_TITLE : EMPTY_WAITING_TITLE} />
        </>
      ) : narrow ? (
        <>
          <div className="flex flex-wrap items-center gap-2">
            {filters}
            <span className="text-caption text-muted-foreground" data-row-count>{count(found.length)}</span>
          </div>
          {found.length === 0
            ? <p className="py-4 text-center text-dense text-muted-foreground" data-empty-text>{EMPTY_SEARCH}</p>
            : <div className="flex flex-col gap-3" data-cards>{found.map((r) => card(r))}</div>}
          {foot}
        </>
      ) : table(foot)}

      {dialog}
    </div>
  );
}
