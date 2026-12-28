import * as React from "react";
import { FetchError } from "@/components/error-state";
import { PageHead } from "@/components/page-head";
import { Attention, type Waiting, attentionItems } from "@/components/overview-attention";
import { Changed } from "@/components/overview-changed";
import { ApprovalRequests, CallsByServer } from "@/components/overview-counts";
import { Decisions, type Shown, Stopped } from "@/components/overview-decisions";
import { Live, readFollow, saveFollow } from "@/components/overview-live";
import { type ChainRead } from "@/components/overview-parts";
import { AccessGuide, AuditStatus, ConfigurationNote, Inventory } from "@/components/overview-summary";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Posture } from "@/components/overview-posture";
import { Setup } from "@/components/overview-setup";
import { SignedIn } from "@/components/overview-signed-in";
import { Tiles } from "@/components/overview-tiles";
import {
  type ApiError,
  type AppRow,
  type ApprovalRow,
  type AuditRow,
  type ConfigAnswer,
  type DecisionsBlock,
  type DraftSummary,
  type OverviewAnswer,
  type Page,
  type RoleRow,
  type SessionRow,
  type SinkRow,
  type EntraStatus,
  entraStatus,
  getConfig,
  listApprovals,
  listApps,
  listAudit,
  listRoles,
  listSessions,
  listSinks,
  overview,
  query,
} from "@/lib/api";
import { canHash, verifyChain } from "@/lib/chain";
import { listDrafts } from "@/lib/drafts-api";
import { proposerWords } from "@/lib/drafts-words";
import {
  type DecisionWindow,
  OVERVIEW_TABS,
  READING_OVERVIEW,
  SUBJECT_APPROVALS,
  SUBJECT_CHAIN,
  SUBJECT_CHANGES,
  SUBJECT_CONFIG,
  SUBJECT_DRAFTS,
  SUBJECT_LAST_HOUR,
  SUBJECT_LIVE,
  SUBJECT_OVERVIEW,
  SUBJECT_ROLES,
  SUBJECT_SERVERS,
  SUBJECT_SESSIONS,
  SUBJECT_SINKS,
  STALE_WHAT,
  type SetupStep,
  VALUE_UNAVAILABLE,
  configRows,
  isAdminHarness,
  readLine,
  refreshFailed,
  staleLine,
  summaryLastRead,
  summaryUnread,
} from "@/lib/config-words";
import { ASSERTION_PURPOSE, type SigningKeyRow, entraBlueprints, listSigningKeys, usesEntra } from "@/lib/keys-api";
import { SUBJECT_KEYS } from "@/lib/keys-words";
import { SUBJECT_ENTRA } from "@/lib/entra-words";
import { addressOf, answersOwn, isOwn, ownDays, ownSpan, ownTrouble, windowAt } from "@/lib/own-period";
import { version as readVersion } from "@/lib/public";
import { routeByKey } from "@/lib/routes";
import { readFailed } from "@/lib/say";
import { adminAreas } from "@/lib/session";
import { type Zone, timeZone, useTimeZone } from "@/lib/timezone";
import { relTimeText } from "@/lib/words";

// waitingOf reads one page of the open drafts as the attention line's
// count and the oldest one's proposer.
function waitingOf(page: Page<DraftSummary>): Waiting {
  const items = page.items || [];
  const oldest = items.reduce<DraftSummary | null>((o, d) => (!o || d.created_at < o.created_at ? d : o), null);
  return { count: items.length, more: !!page.next_cursor, who: oldest ? proposerWords(oldest.proposer, "", oldest.source).name : "", at: oldest ? oldest.created_at : "" };
}

// Overview separates daily decisions and attention from activity and system
// details. Each read keeps its permissions, last successful value and timestamp
// across tabs; a forbidden read clears only the affected data.

const route = routeByKey("overview");

// The page re-reads every 30 s, the interval the head's line names.
const POLL_MS = 30000;
// A window other than the 24 hours re-reads on its own while it is on
// screen: the minutes of the last hour every 5 s, every other one every
// 30 s like the page.
const HOUR_POLL_MS = 5000;
// The chain window this browser re-hashes on every read. The Audit tile's
// sentence names the same 25 records.
const CHAIN_WINDOW = 25;
const LIVE_WINDOW = 20;
const SESSION_WINDOW = 10;
const CHANGED_WINDOW = 6;
// What changed reads the two record types of a change: admin records, a
// policy change among them, and identity records. The endpoint applies a
// full record type in the store before the limit, so each read is the
// newest records of its type however busy the chain is, and the screen
// merges the two answers by sequence.
const CHANGE_TYPES = ["straza.audit.admin", "straza.audit.identity"];
const CHANGE_SCAN = 200;

type Read<T> = { value: T | null; denied: boolean; problem: string };

// fold reads one settled answer: the value, the seat that may not ask, or
// the sentence a failed read prints. A 401 is the session lane's to
// handle, so it says nothing here.
function fold<T>(r: PromiseSettledResult<T>, subject: string): Read<T> {
  if (r.status === "fulfilled") return { value: r.value, denied: false, problem: "" };
  const err = r.reason as ApiError;
  if (err.status === 401) return { value: null, denied: false, problem: "" };
  if (err.status === 403) return { value: null, denied: true, problem: "" };
  return { value: null, denied: false, problem: readFailed(subject, err) };
}

// keep holds the last good data behind an error: a read that failed leaves
// what the page already showed, and a seat that may not read drops it.
function keep<T>(previous: T | null, read: Read<T>): T | null {
  if (read.value !== null) return read.value;
  return read.denied ? null : previous;
}

// foldChanges merges the two type reads into the newest records. They
// share the audit area, so one refusal refuses both.
function foldChanges(results: PromiseSettledResult<AuditRow[]>[]): Read<AuditRow[]> {
  const bySeq = new Map<number, AuditRow>();
  let denied = false;
  let problem = "";
  let answered = false;
  for (const r of results) {
    const read = fold(r, SUBJECT_CHANGES);
    if (read.value) {
      answered = true;
      for (const row of read.value) bySeq.set(row.seq, row);
    }
    if (read.denied) denied = true;
    if (read.problem && !problem) problem = read.problem;
  }
  if (denied) return { value: null, denied: true, problem: "" };
  if (!answered) return { value: null, denied: false, problem };
  return { value: [...bySeq.values()].sort((a, b) => b.seq - a.seq).slice(0, CHANGED_WINDOW), denied: false, problem };
}

// readChain takes the newest records and re-hashes them here, the way the
// Audit screen does, so the word intact is proven in this browser.
async function readChain(): Promise<{ head: number; broken: number }> {
  const batch = await listAudit(query({ order: "desc", limit: CHAIN_WINDOW }));
  const rows = (batch || []).slice().reverse();
  if (!rows.length) return { head: 0, broken: 0 };
  const head = rows[rows.length - 1].seq;
  if (!canHash) return { head, broken: 0 };
  const verdict = await verifyChain(rows, null);
  return { head, broken: verdict.ok ? 0 : verdict.brokenSeq };
}

type Problem = { subject: string; detail: string; lastRead?: Date | null };

type State = {
  answer: OverviewAnswer | null;
  config: ConfigAnswer | null;
  configDenied: boolean;
  approvals: ApprovalRow[] | null;
  approvalsDenied: boolean;
  drafts: Waiting | null;
  // keys is the client assertion key list, read for a full administrator
  // only, the one seat that can act on its attention lines.
  keys: SigningKeyRow[] | null;
  // blueprints are the providers' Entra blueprints, read with the keys,
  // and null when not known.
  blueprints: string[] | null;
  // entra is the state of the read of Entra, and held the roles whose
  // group in Entra holds removals, read only while one does.
  entra: EntraStatus | null;
  held: RoleRow[] | null;
  apps: AppRow[] | null;
  sinks: SinkRow[] | null;
  sessions: SessionRow[] | null;
  sessionsDenied: boolean;
  changed: AuditRow[] | null;
  auditDenied: boolean;
  chain: ChainRead;
  lastRead: Date | null;
  completed: boolean;
  answerDenied: boolean;
  readTimes: Record<string, Date>;
  problems: Problem[];
};

const START: State = {
  answer: null,
  config: null,
  configDenied: false,
  approvals: null,
  approvalsDenied: false,
  drafts: null,
  keys: null,
  blueprints: null,
  entra: null,
  held: null,
  apps: null,
  sinks: null,
  sessions: null,
  sessionsDenied: false,
  changed: null,
  auditDenied: false,
  chain: { word: "unknown", seq: 0 },
  lastRead: null,
  completed: false,
  answerDenied: false,
  readTimes: {},
  problems: [],
};

type LiveState = { rows: AuditRow[] | null; base: number | null; denied: boolean; problem: string };

const LIVE_START: LiveState = { rows: null, base: null, denied: false, problem: "" };

// ViewWindow is a window the panels read on their own lane, every window
// but the 24 hours, which the page's own read carries.
type ViewWindow = Exclude<DecisionWindow, "day">;

// ViewState is the lane of the window on the switch: null while it is the
// 24 hours. problem is the sentence a failed read prints at the top of the
// page, and at is when the block on screen was read.
type ViewState = { win: ViewWindow; block: DecisionsBlock | null; why: Shown["why"]; problem: string; at: Date | null };

const viewStart = (win: ViewWindow): ViewState => ({ win, block: null, why: "reading", problem: "", at: null });

// viewAt is the lane of a window, null for the 24 hours.
const viewAt = (win: DecisionWindow): ViewState | null => (win === "day" ? null : viewStart(win));

// counts says whether an answer counts the window it was asked for: the
// minutes for the hour, more than the 24 hours for 7 and 30 days, and the
// first hour of a period of the reader's own. A Straza that knows no window
// answers the 24 hours alone.
const counts = (win: ViewWindow, zone: Zone, block: DecisionsBlock | undefined): block is DecisionsBlock =>
  !!block && (win === "hour" ? !!block.minutes : isOwn(win) ? answersOwn(block.since, win, zone) : block.buckets.length > 24);

export function Overview() {
  const [state, setState] = React.useState<State>(START);
  const [roles, setRoles] = React.useState<RoleRow[] | null>(null);
  const [rolesProblem, setRolesProblem] = React.useState("");
  const [follow, setFollow] = React.useState<boolean>(readFollow);
  const [live, setLive] = React.useState<LiveState>(LIVE_START);
  const [view, setView] = React.useState<ViewState | null>(() => viewAt(windowAt(window.location.search)));
  const [serverCommit, setServerCommit] = React.useState("");
  const [tick, setTick] = React.useState(0);
  const [tab, setTab] = React.useState("summary");
  const systemTrigger = React.useRef<HTMLButtonElement>(null);
  const openSystem = () => { setTab("system"); systemTrigger.current?.focus(); };

  // A box's client build is measured against the commit of the build the
  // sidebar prints, so it is read from the same place, once.
  React.useEffect(() => {
    let alive = true;
    void readVersion().then((v) => { if (alive && v) setServerCommit(v.commit); });
    return () => { alive = false; };
  }, []);

  const readAll = React.useCallback(async () => {
    const changeQuery = (type: string) => listAudit(query({ order: "desc", limit: CHANGE_SCAN, type }));
    const full = adminAreas() === null;
    const [ovR, cfgR, apR, chainR, sinkR, sessR, appsR, adminR, identityR, draftsR, keysR, blueprintsR, entraR] = await Promise.allSettled([
      overview(),
      getConfig(),
      listApprovals("pending"),
      readChain(),
      listSinks(),
      listSessions(query({ status: "active", sort: "last_seen", order: "desc", limit: SESSION_WINDOW })),
      listApps(),
      changeQuery(CHANGE_TYPES[0]),
      changeQuery(CHANGE_TYPES[1]),
      listDrafts("state=open&limit=200"),
      full ? listSigningKeys() : Promise.resolve(null),
      full ? entraBlueprints() : Promise.resolve(null),
      entraStatus(),
    ]);
    // The roles are read only while a role's group holds removals, to name
    // each one.
    const entraRead = fold(entraR, SUBJECT_ENTRA);
    const heldR = (await Promise.allSettled([entraRead.value && entraRead.value.enabled && entraRead.value.held > 0 ? listRoles() : Promise.resolve(null)]))[0];
    const held = fold(heldR, SUBJECT_ROLES);

    const ov = fold(ovR, SUBJECT_OVERVIEW);
    const cfg = fold(cfgR, SUBJECT_CONFIG);
    const approvals = fold(apR, SUBJECT_APPROVALS);
    const chain = fold(chainR, SUBJECT_CHAIN);
    const sinks = fold(sinkR, SUBJECT_SINKS);
    const sessions = fold(sessR, SUBJECT_SESSIONS);
    const apps = fold(appsR, SUBJECT_SERVERS);
    const changes = foldChanges([adminR, identityR]);
    const drafts = fold(draftsR, SUBJECT_DRAFTS);
    const keys = fold(keysR, SUBJECT_KEYS);

    const problems: Problem[] = [
      { subject: SUBJECT_OVERVIEW, detail: ov.problem },
      { subject: SUBJECT_CONFIG, detail: cfg.problem },
      { subject: SUBJECT_APPROVALS, detail: approvals.problem },
      { subject: SUBJECT_CHAIN, detail: chain.problem },
      { subject: SUBJECT_SINKS, detail: sinks.problem },
      { subject: SUBJECT_SESSIONS, detail: sessions.problem },
      { subject: SUBJECT_SERVERS, detail: apps.problem },
      { subject: SUBJECT_CHANGES, detail: changes.problem },
      { subject: SUBJECT_DRAFTS, detail: drafts.problem },
      { subject: SUBJECT_KEYS, detail: keys.problem },
      { subject: SUBJECT_ENTRA, detail: entraRead.problem },
      { subject: SUBJECT_ROLES, detail: held.problem },
    ].filter((p) => p.detail);

    setState((prev) => ({
      answer: keep(prev.answer, ov),
      config: keep(prev.config, cfg),
      configDenied: cfg.denied,
      approvals: approvals.value ? approvals.value.approvals || [] : approvals.denied ? null : prev.approvals,
      approvalsDenied: approvals.denied,
      drafts: drafts.value ? waitingOf(drafts.value) : drafts.denied ? null : prev.drafts,
      keys: keys.value ? keys.value.filter((k) => k.purpose === ASSERTION_PURPOSE) : keys.denied ? null : prev.keys,
      blueprints: blueprintsR.status === "fulfilled" ? blueprintsR.value : null,
      entra: keep(prev.entra, entraRead),
      held: held.value ? held.value.filter((r) => r.entra?.state === "held") : held.denied || (entraRead.value && !entraRead.value.held) ? null : prev.held,
      apps: keep(prev.apps, apps),
      sinks: keep(prev.sinks, sinks),
      sessions: sessions.value ? sessions.value.items || [] : sessions.denied ? null : prev.sessions,
      sessionsDenied: sessions.denied,
      changed: keep(prev.changed, changes),
      auditDenied: chain.denied || changes.denied,
      chain: chain.denied
        ? { word: "seat", seq: 0 }
        : !chain.value
          ? prev.chain
          : !canHash
            ? { word: "unverified", seq: chain.value.head }
            : chain.value.broken
              ? { word: "broken", seq: chain.value.broken }
              : { word: "intact", seq: chain.value.head },
      lastRead: ov.denied ? null : ov.value !== null ? new Date() : prev.lastRead,
      completed: true,
      answerDenied: ov.denied,
      readTimes: Object.fromEntries([
        [SUBJECT_OVERVIEW, ov], [SUBJECT_CONFIG, cfg], [SUBJECT_APPROVALS, approvals], [SUBJECT_CHAIN, chain],
        [SUBJECT_SINKS, sinks], [SUBJECT_SESSIONS, sessions], [SUBJECT_SERVERS, apps], [SUBJECT_CHANGES, changes], [SUBJECT_DRAFTS, drafts],
      ].flatMap(([subject, read]) => {
        const key = subject as string;
        const r = read as Read<unknown>;
        const stamp = r.denied ? undefined : r.value !== null && !r.problem ? new Date() : prev.readTimes[key];
        return stamp ? [[key, stamp]] : [];
      })),
      problems,
    }));
  }, []);

  React.useEffect(() => { void readAll(); }, [readAll, tick]);

  React.useEffect(() => {
    const t = setInterval(() => { if (!document.hidden) setTick((n) => n + 1); }, POLL_MS);
    return () => clearInterval(t);
  }, []);

  const readLive = React.useCallback(async () => {
    try {
      const batch = await listAudit(query({ order: "desc", limit: LIVE_WINDOW }));
      const rows = batch || [];
      setLive((prev) => ({ rows, base: prev.base === null && rows.length ? rows[0].seq : prev.base, denied: false, problem: "" }));
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      setLive((prev) => ({ ...prev, denied: err.status === 403, problem: err.status === 403 ? "" : readFailed(SUBJECT_LIVE, err) }));
    }
  }, []);

  // The live window rides the same tick, and turning the switch on reads at
  // once rather than waiting for the next one.
  React.useEffect(() => {
    if (!follow) return;
    void readLive();
  }, [follow, readLive, tick]);

  const onFollow = (on: boolean) => {
    saveFollow(on);
    setFollow(on);
    if (!on) setLive(LIVE_START);
  };

  // readView asks for the window's block, a period of the reader's own by
  // the instants its days have in zone. Days strazad would refuse are not
  // asked for: their fields say why. An answer that lands after the switch
  // moved to another window or the header to another zone is dropped, a
  // failed refresh keeps the block on screen, and a seat that may not read
  // drops it.
  const readView = React.useCallback(async (win: ViewWindow, zone: Zone) => {
    if (isOwn(win) && ownTrouble(ownDays(win).first, ownDays(win).last, zone)) return;
    const mine = (prev: ViewState | null) => prev !== null && prev.win === win && (!isOwn(win) || timeZone() === zone);
    try {
      const block = (await overview(isOwn(win) ? ownSpan(win, zone) : win)).decisions;
      setView((prev) => !mine(prev) ? prev : counts(win, zone, block) ? { win, block, why: "", problem: "", at: new Date() } : { ...viewStart(win), why: "unsupported" });
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      setView((prev) => !prev || !mine(prev) ? prev : err.status === 403
        ? { ...viewStart(win), why: "denied" }
        : { ...prev, why: prev.block ? "" : "unread", problem: readFailed(win === "hour" ? SUBJECT_LAST_HOUR : SUBJECT_OVERVIEW, err) });
    }
  }, []);

  // A window is read at once when the switch picks it, then on its own
  // interval, which ends when the window or its tab goes and skips a
  // hidden page.
  const viewWin = view !== null && tab === "summary" ? view.win : null;
  const zone = useTimeZone();
  // The zone moves the hours of a period of the reader's own alone.
  const viewZone = viewWin && isOwn(viewWin) ? zone : "utc";
  React.useEffect(() => {
    if (!viewWin) return;
    void readView(viewWin, viewZone);
    const t = setInterval(() => { if (!document.hidden) void readView(viewWin, viewZone); }, viewWin === "hour" ? HOUR_POLL_MS : POLL_MS);
    return () => clearInterval(t);
  }, [viewWin, viewZone, readView]);
  // The address names the window, so a reload and a link show it again.
  const onWindow = (win: DecisionWindow) => {
    window.history.replaceState(window.history.state, "", window.location.pathname + addressOf(win));
    setView((prev) => (prev?.win === win ? prev : viewAt(win)));
  };

  const answer = state.answer;
  const rows = state.config ? configRows(state.config) : null;
  const governed = state.sessions ? state.sessions.filter((s) => !isAdminHarness(s.harness)) : null;

  // Day zero: the setup list takes the place of Needs attention while no
  // agent has ever checked in and the first three steps are not done.
  const marks: Partial<Record<SetupStep["key"], boolean>> = {
    server: answer?.apps?.total === undefined ? undefined : answer.apps.total > 0,
    role: roles ? roles.some((r) => r.kind !== "straza") : undefined,
    policy: answer?.policies?.active === undefined ? undefined : answer.policies.active > 0,
    floor: state.config?.governance?.min_attestation === undefined ? undefined : state.config.governance.min_attestation === "managed",
  };
  const showSetup = governed !== null && governed.length === 0 && answer?.apps?.total !== undefined && answer?.policies?.active !== undefined && !(marks.server && marks.role && marks.policy);

  // The roles list is read only while the setup list is up, because the
  // only thing it answers there is whether a role exists yet.
  React.useEffect(() => {
    if (!showSetup) return;
    void listRoles().then(
      (rs) => { setRoles(rs || []); setRolesProblem(""); },
      (e) => {
        const err = e as ApiError;
        // A seat that may not read roles leaves the step unmarked; any
        // other failure says so above the list.
        setRolesProblem(err.status === 401 || err.status === 403 ? "" : readFailed(SUBJECT_ROLES, err));
      },
    );
  }, [showSetup, tick]); // eslint-disable-line react-hooks/exhaustive-deps

  const problems: Problem[] = [
    ...state.problems,
    ...(rolesProblem && showSetup ? [{ subject: SUBJECT_ROLES, detail: rolesProblem }] : []),
    ...(live.problem ? [{ subject: SUBJECT_LIVE, detail: live.problem }] : []),
  ];
  // A failed read of the window names its subject once, beside a failed
  // read of the page that names the same one.
  const viewSubject = view?.win === "hour" ? SUBJECT_LAST_HOUR : SUBJECT_OVERVIEW;
  if (view?.problem && !problems.some((p) => p.subject === viewSubject)) problems.push({ subject: viewSubject, detail: view.problem, lastRead: view.at });
  // shown is what the statistics panels show: the page's own answer for the
  // 24 hours, else the window's lane.
  const shown: Shown = view
    ? { win: view.win, block: view.block, why: view.why }
    : { win: "day", block: answer?.decisions || null, why: answer?.decisions ? "" : state.answerDenied ? "denied" : "unread" };
  const fresh = live.rows && live.base !== null ? live.rows.filter((r) => r.seq > (live.base as number)).length : 0;
  const stale = (subject: string) => state.problems.some((p) => p.subject === subject) && state.readTimes[subject]
    ? relTimeText(state.readTimes[subject].toISOString()) : undefined;
  const attentionProps = { chain: state.chain, apps: state.apps, approvals: state.approvals, drafts: state.drafts, keys: state.keys, entra: usesEntra(state.blueprints), entraRead: state.entra, held: state.held, push: answer?.push, sinks: state.sinks, relaxed: [] };
  const hasAttention = attentionItems(attentionProps).length > 0;
  const attention = <Attention {...attentionProps} compact onDetails={tab === "system" ? undefined : openSystem} incomplete={!rows || rows.some((r) => r.value === VALUE_UNAVAILABLE) || problems.length > 0} />;

  if (!state.completed) {
    return (
      <>
        <PageHead label={route.label} description="" />
        <p className="px-6 py-5 text-dense text-muted-foreground">{READING_OVERVIEW}</p>
      </>
    );
  }

  return (
    <div className="overview-page" data-overview>
      <PageHead label={route.label} description="" actions={<AccessGuide />} />
      <div className="overview-content">
        <Tabs value={tab} onValueChange={setTab}>
          <div className="overview-tabs-row">
            <TabsList variant="line" aria-label={OVERVIEW_TABS.label}>
              <TabsTrigger value="summary">{OVERVIEW_TABS.summary}</TabsTrigger>
              <TabsTrigger value="activity">{OVERVIEW_TABS.activity}</TabsTrigger>
              <TabsTrigger ref={systemTrigger} value="system">{OVERVIEW_TABS.system}</TabsTrigger>
            </TabsList>
            <span className="overview-read-line" data-read-line>{state.lastRead ? (stale(SUBJECT_OVERVIEW) ? summaryLastRead(stale(SUBJECT_OVERVIEW) || "") : readLine(relTimeText(state.lastRead.toISOString()))) : summaryUnread(state.answerDenied)}</span>
          </div>
          {problems.length > 0 && <details className="overview-read-errors" data-read-errors>
            <summary>{refreshFailed(problems.length)}</summary>
            {problems.map((p) => <FetchError key={p.subject} subject={p.subject} detail={p.detail} lastRead={p.lastRead || state.readTimes[p.subject] || null} />)}
          </details>}
          <TabsContent value={tab}>
            {tab === "system" ? <div className="overview-system">
              {attention}
              <Tiles answer={answer} approvals={state.approvals} approvalsDenied={state.approvalsDenied} chain={state.chain} denied={state.answerDenied} stale={{ summary: stale(SUBJECT_OVERVIEW), approvals: stale(SUBJECT_APPROVALS), chain: stale(SUBJECT_CHAIN) }} />
              {stale(SUBJECT_CONFIG) && <p className="overview-stale">{staleLine(STALE_WHAT.config, stale(SUBJECT_CONFIG) || "")}</p>}
              <Posture rows={rows} denied={state.configDenied} expanded />
              {stale(SUBJECT_SESSIONS) && <p className="overview-stale">{staleLine(STALE_WHAT.sessions, stale(SUBJECT_SESSIONS) || "")}</p>}
              <SignedIn rows={state.sessions} denied={state.sessionsDenied} serverCommit={serverCommit} expanded />
            </div> : tab === "activity" ? <div className="overview-activity">
              {state.chain.word === "broken" && attention}
              <Changed rows={state.changed} denied={state.auditDenied} stale={stale(SUBJECT_CHANGES)} />
              <Live on={follow} onChange={onFollow} rows={live.rows} fresh={fresh} denied={live.denied} />
              <AuditStatus chain={state.chain} stale={stale(SUBJECT_CHAIN)} onDetails={openSystem} />
            </div> : <>
              <Inventory answer={answer} denied={state.answerDenied} />
              {showSetup && <Setup marks={marks} />}
              <div className="overview-monitor">
                <div>
                  {stale(SUBJECT_OVERVIEW) && <p className="overview-stale">{staleLine(STALE_WHAT.decisions, stale(SUBJECT_OVERVIEW) || "")}</p>}
                  <Decisions shown={shown} onWindow={onWindow} />
                </div>
                <div className="overview-monitor-side">
                  {(!showSetup || hasAttention) && attention}
                  <ConfigurationNote rows={rows} denied={state.configDenied} stale={stale(SUBJECT_CONFIG)} onDetails={openSystem} />
                </div>
              </div>
              <div className="overview-monitor-lower">
                <div className="overview-lower-row">
                  <Stopped shown={shown} />
                  <ApprovalRequests shown={shown} />
                </div>
                <div className="overview-lower-row2">
                  <CallsByServer shown={shown} apps={state.apps} />
                </div>
              </div>
              <AuditStatus chain={state.chain} stale={stale(SUBJECT_CHAIN)} onDetails={openSystem} />
            </>}
          </TabsContent>
        </Tabs>
      </div>
    </div>
  );
}
