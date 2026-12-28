import * as React from "react";
import { DownloadIcon, Loader2Icon, LockIcon, RefreshCwIcon, ServerOffIcon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button, DANGER_FILL } from "@/components/ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { EmptyState } from "@/components/empty-state";
import { FetchError, RefusedError, StoredNote } from "@/components/error-state";
import { HelpTip } from "@/components/help-tip";
import { Chip, OutcomeChip, Pill, Tag } from "@/components/chip";
import { FilePills } from "@/components/file-pills";
import { KIND_ICON, KindTile } from "@/components/kind-icon";
import { PATH_WRAP, PathText } from "@/components/path-text";
import { PageHead } from "@/components/page-head";
import { RoleKindTag } from "@/components/role-kind";
import { ServerActivity } from "@/components/server-activity";
import type { ChangeWhich } from "@/components/server-change-sheet";
import { ObjectsReadContext, useObjectsRead } from "@/components/server-listing";
import { ServerOverview } from "@/components/server-overview";
import { SetupCard } from "@/components/server-setup";
import { ServerRolesTab } from "@/components/server-roles-tab";
import { StatusBadge } from "@/components/status-badge";
import { TestACall } from "@/components/test-a-call";
import { SaveNoteLine, useDraftSave } from "@/components/use-draft-save";
import { type ApiError, type AppRow, type BindingRow, type PreviewEntry, type RoleRow, type ToolRow, appLogs, catalogPreview, disableApp, enableApp, getConfig, listApps, listAudit, listBindings, listRoles, listTools, recheckApp } from "@/lib/api";
import { OUTCOME_WORD, type Outcome } from "@/lib/chip-words";
import { fileLimits, requestWords } from "@/lib/file-words";
import { manifestYAML } from "@/lib/manifest";
import {
  BANNER, FROM_SUMMARY, LAST_CALL_NOT_READABLE, LAST_CALL_UNREAD, NOT_CHECKED_YET, NO_MANIFEST_LINE, NO_ROLE_ACCESS, POLICY_NOT_READABLE, REACH_NOT_READABLE, REMOVE_DELETES, REMOVE_NO_ROLE, REMOVE_RULES_STAY,
  ROLE_ACCESS_NOT_READABLE, SINCE_NOT_RECORDED, fileParts, lockedServerTitle, sinceWhile, toolsWhile,
  didNotRun,
} from "@/lib/server-words";
import { navigate } from "@/lib/router";
import { routeByKey } from "@/lib/routes";
import { CHANGE_PATH_REST, ENABLE_REST, NO_TOOLS_REST, ONLY_GLOBAL_REST, PAUSE_REST, addressAndToolsHeld, runtimeOf } from "@/lib/runtime-words";
import { REMOVE_OPEN, SAVE_DRAFT, removeTitle, removedToast } from "@/lib/save-words";
import { storedNotLoaded } from "@/lib/say";
import { TAB_ROLES, TOOLS_TAB_LINE } from "@/lib/server-roles-words";
import { adminAreas, mayChange, mayWrite } from "@/lib/session";
import { notify } from "@/lib/notify";
import { POLICY_HELP, aboutServer, absTime, noToolWords, probeSay, probeWords, reachedBy, relTimeText, removedAt, runWord } from "@/lib/words";
import { downloadText } from "@/lib/utils";

// The Change sheets load when one is first opened, so their code stays out
// of the entry page's gzipped budget.
const ChangeSheet = React.lazy(() => import("@/components/server-change-sheet").then((m) => ({ default: m.ChangeSheet })));
// The tab of a pinned object type loads when it is first opened, with its
// words, for the same reason.
const ServerObjects = React.lazy(() => import("@/components/server-objects").then((m) => ({ default: m.ServerObjects })));

type Props = { id: string; tab?: string };

const TABS = ["overview", "tools", "objects", "roles", "activity", "manifest"] as const;
type Tab = (typeof TABS)[number];

const route = routeByKey("servers");
const CAPS = "text-caption font-semibold uppercase tracking-[.06em] text-muted-foreground";
const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";


// LastCall is reading until the audit read answers, since the page opens
// without it.
type LastCall = { kind: "none" } | { kind: "reading" } | { kind: "unread" } | { kind: "closed" } | { kind: "call"; user: string; tool: string; t: string; verdict: string };
type Data = { app: AppRow; tools: ToolRow[]; bindings: BindingRow[]; bindingsRead: boolean; roles: RoleRow[]; last: LastCall; toolsRead: boolean };
type State = { kind: "loading" } | { kind: "missing" } | { kind: "locked"; message: string } | { kind: "error"; message: string } | { kind: "ready"; data: Data; problem: string | null; lastRead: Date };
type Problem = { subject: string; unreachable: boolean; sentence: string; stored?: boolean };
type Busy = "recheck" | "pause" | "enable" | null;

// Run is one outcome in a tool's Policy cell: the word on the chip, the
// policies that decide it as tags under it, and the roles it holds for
// when the reaching roles do not share one outcome. RUN_OUTCOME reads the
// word back as its outcome, for the outcome chip. A preview that could not
// be read keeps its own hue, and a server that is not running is a plain
// chip.
type Run = { word: string; sets: string[]; roles: string[] };
const RUN_OUTCOME: Record<string, Outcome> = { [OUTCOME_WORD.allowed]: "allowed", [OUTCOME_WORD.approval]: "approval", [OUTCOME_WORD.denied]: "denied", [OUTCOME_WORD.none]: "none" };

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

// lastCallOf reads the newest gateway decision about this server out of the
// audit rows, which the q filter matches loosely, so the server is checked
// on the record itself, and a call from before the newest removal of a
// server with this name belongs to that server. The name shown is the
// username the list resolved, since the record's own user field is an id.
function lastCallOf(rows: { ce: string; username?: string }[], name: string): LastCall {
  const cut = removedAt(rows, name);
  for (const r of rows) {
    let ce: { type?: string; time?: string; data?: Record<string, unknown> } | null = null;
    try { ce = JSON.parse(r.ce); } catch { continue; }
    if (!ce || ce.type !== "straza.audit.mcp" || (cut && Date.parse(ce.time || "") <= cut)) continue;
    const d = ce.data || {};
    // The record of how a call ended carries no effect and is no call.
    if (!d.effect) continue;
    const about = aboutServer(d, name);
    if (!about.mine) continue;
    const effect = String(d.effect || "");
    const verdict = effect === "allow" ? "allowed" : effect === "approve" || effect === "confirm" ? "needs approval" : "denied";
    return { kind: "call", user: r.username || String(d.user || "") || "a session", tool: about.tool, t: ce?.time || "", verdict };
  }
  return { kind: "none" };
}

function lastCallWords(last: LastCall): string {
  if (last.kind === "call") return "Last call: " + last.user + " called " + last.tool + " " + relTimeText(last.t) + ", " + last.verdict + ".";
  if (last.kind === "reading") return "Reading the audit trail.";
  if (last.kind === "unread") return LAST_CALL_UNREAD;
  if (last.kind === "closed") return LAST_CALL_NOT_READABLE;
  return "Last call: none recorded.";
}

// Banner is the status in words only: the badge, the state, the tool count
// or the reason, since when, the last check, who reaches it as tags with
// their kind's icon, the last call.
function Banner({ app, reach, roles, last, reachReadable }: { app: AppRow; reach: string[]; roles: RoleRow[]; last: LastCall; reachReadable: boolean }) {
  const status = app.status || "unknown";
  // A running or degraded server is answered from its live instance, which
  // omits an empty tool list. Any other status is answered from the stored
  // row, which carries no tool list and no status time at all.
  const live = status === "running" || status === "degraded";
  const tools = app.tools !== undefined ? app.tools.length : live ? 0 : toolsWhile(status);
  const since = app.status_since ? absTime(app.status_since) : live ? SINCE_NOT_RECORDED : sinceWhile(status);
  return (
    <section className="server-status" data-server-status={status} aria-label={BANNER.title}>
      <header><h2>{BANNER.title}</h2><StatusBadge status={status} />{app.paused && <Chip tone="warn">{BANNER.paused}</Chip>}</header>
      <dl>
        <div><dt>{BANNER.tools}</dt><dd>{tools}</dd></div>
        <div><dt>{BANNER.checked}</dt><dd title={app.last_probe_at ? absTime(app.last_probe_at) : undefined}>{app.last_probe_at ? relTimeText(app.last_probe_at) : NOT_CHECKED_YET}</dd></div>
        <div><dt>{status === "running" ? BANNER.runningSince : BANNER.statusSince}</dt><dd>{since}</dd></div>
        <div><dt>{BANNER.access}</dt><dd>{reach.length ? <>{reach.map((r) => <RoleKindTag key={r} name={r} role={roles.find((x) => x.name === r)} />)}{!reachReadable ? FROM_SUMMARY : ""}</> : !reachReadable ? ROLE_ACCESS_NOT_READABLE : NO_ROLE_ACCESS}</dd></div>
        <div className="server-last-call"><dt>{BANNER.lastCall}</dt><dd>{lastCallWords(last).replace(/^Last call: /, "")}</dd></div>
      </dl>
      {status !== "running" && app.detail && <details className="server-diagnostics" open={status === "failed"}><summary>{BANNER.diagnostics}</summary><p>{probeWords(app.detail, app.url)}</p></details>}
    </section>
  );
}

// ToolsTab answers "who can call X": each tool with who reaches it and, from
// the catalog preview per reaching role, how a call would run.
// ToolsTab answers who can call each exposed tool. Which tools are exposed
// is a manifest setting, so the tab carries the same door as the Settings
// card, onChange, and none for a server the console cannot change. A REST
// API server's door opens its Change tools sheet, and held is the line
// that stands in its place for a person who may not change its tools.
// ownAdmin says the person changes this server through its admin role, so
// the tab says where they give a role its tools.
function ToolsTab({ app, tools, bindings, roles, reachReadable, policyReadable, ownAdmin, onChange, held }: { app: AppRow; tools: ToolRow[]; bindings: BindingRow[]; roles: RoleRow[]; reachReadable: boolean; policyReadable: boolean; ownAdmin: boolean; onChange: (() => void) | null; held: string }) {
  // No previews are asked for when the Policy column is not readable: the
  // preview is a read of the whole apps area, refused as the tool list was.
  const reach = policyReadable ? bindings.filter((b) => b.app === app.name).map((b) => b.role).filter((r, i, xs) => xs.indexOf(r) === i).sort() : [];
  const reachKey = reach.join(",");
  const [previews, setPreviews] = React.useState<Record<string, Record<string, PreviewEntry> | null>>({});
  React.useEffect(() => {
    let alive = true;
    for (const role of reachKey ? reachKey.split(",") : []) {
      catalogPreview(role, app.name).then(
        (res) => {
          if (!alive) return;
          const byTool: Record<string, PreviewEntry> = {};
          for (const e of res?.entries || []) if (e.tool) byTool[e.tool] = e;
          setPreviews((p) => ({ ...p, [role]: byTool }));
        },
        () => { if (alive) setPreviews((p) => ({ ...p, [role]: null })); },
      );
    }
    return () => { alive = false; };
  }, [reachKey, app.name]);

  const known = tools.filter((t) => t.app === app.name);
  const names = known.length ? known : (app.tools || []).map((n) => ({ id: n, app: app.name, app_id: app.id, name: n, description: "" }));
  const status = app.status || "unknown";
  // howItRuns answers a plain sentence where no outcome can be said, else
  // the outcomes of the reaching roles folded by word. A tool no role
  // reaches has the outcome no access. Under an outcome stand the policy
  // sets that decide it, then the roles it holds for when the reaching
  // roles do not share one outcome.
  const howItRuns = (tool: string): string | Run[] => {
    if (!policyReadable) return "not readable";
    const rs = reachedBy(bindings, app.name, tool);
    if (!rs.length) return [{ word: OUTCOME_WORD.none, sets: [], roles: [] }];
    const folded: { word: string; sets: string[]; roles: string[] }[] = [];
    for (const r of rs) {
      const p = previews[r];
      if (p === undefined) return "reading";
      const e = p ? p[tool] : undefined;
      const word = p === null ? "unknown" : runWord(e && { status: e.status }) || "no access";
      // The set is named where a policy gates or denies the tool, as runWord names it.
      const set = e && (e.status === "approve_gated" || e.status === "hidden_policy") ? e.setName : "";
      let run = folded.find((f) => f.word === word);
      if (!run) folded.push((run = { word, sets: [], roles: [] }));
      run.roles.push(r);
      if (set && !run.sets.includes(set)) run.sets.push(set);
    }
    return folded.map((f) => ({ word: f.word, sets: f.sets, roles: folded.length > 1 ? f.roles : [] }));
  };
  const offered = app.offered?.length;
  // A REST API server's tools are its document: no exposure line, the
  // access mark and the request of each tool in two more columns, and what
  // each does from the document, since the tools list refuses a server's
  // own admin. A tool the document does not hold says the list's words.
  const rest = runtimeOf(app) === "rest";
  const restTools = app.manifest?.straza?.runtime?.rest?.tools || [];
  const docOf = (tool: string) => restTools.find((t) => t.name === tool);
  const exposedWords = offered === undefined || rest ? "" : offered === names.length ? "Every tool the server lists is exposed." : names.length + " of the " + offered + " tools the server lists are exposed.";
  return (
    <div>
      {(exposedWords || onChange || ownAdmin) && (
        <div className="mb-3 flex flex-wrap items-center gap-2" data-tools-head>
          <p className="min-w-0 flex-1 text-caption text-muted-foreground">{exposedWords}</p>
          {held && <span className="text-caption text-muted-foreground" data-held-door>{held}</span>}
          {ownAdmin && <span className="text-caption text-muted-foreground" data-roles-door>{TOOLS_TAB_LINE}</span>}
          {onChange && <Button variant="outline" size="sm" onClick={onChange}>Change tools</Button>}
        </div>
      )}
      <div className="overflow-x-auto rounded-md border border-border">
        <Table data-server-tools>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead className={rest ? "w-[17%]" : "w-[20%]"}>Tool</TableHead>
              <TableHead>What it does</TableHead>
              {rest && <TableHead className="w-[96px]">Access</TableHead>}
              {rest && <TableHead className="w-[20%]">Request</TableHead>}
              <TableHead className={rest ? "w-[19%]" : "w-[18%]"}>Reached by</TableHead>
              <TableHead className={rest ? "w-[124px]" : "w-[24%]"}><span className="inline-flex items-center gap-1">Policy<HelpTip label="Policy" text={POLICY_HELP} /></span></TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {names.length === 0 && (
              <TableRow>
                <TableCell colSpan={rest ? 6 : 4} className="whitespace-normal text-muted-foreground">
                  {rest ? NO_TOOLS_REST : noToolWords(status, app.detail, app.url)}
                </TableCell>
              </TableRow>
            )}
            {names.map((t) => {
              const rs = reachedBy(bindings, app.name, t.name);
              const how = howItRuns(t.name);
              const doc = rest ? docOf(t.name) : undefined;
              const request = requestWords(doc?.request);
              return (
                <TableRow key={t.name} className="text-dense">
                  <TableCell className="align-top font-mono text-foreground">{t.name}</TableCell>
                  <TableCell className="whitespace-normal align-top text-text-2">{doc ? doc.description : t.description}</TableCell>
                  {rest && <TableCell className="align-top">{doc?.access && <Pill data-access={doc.access}>{doc.access}</Pill>}</TableCell>}
                  {rest && <TableCell className="whitespace-normal align-top">{request && <Tag className={"max-w-full " + PATH_WRAP} data-request><PathText>{request}</PathText></Tag>}{/* The pills take the width the request gives the column, so a long type leaves What it does its room. */}<FilePills limits={fileLimits(doc?.body)} className="mt-1.5 min-w-[190px] [contain:inline-size]" /></TableCell>}
                  <TableCell className="align-top">{!reachReadable ? <span className="text-muted-foreground">not readable</span> : rs.length ? <span className="flex flex-wrap gap-y-1" data-reached-by>{rs.map((r) => <RoleKindTag key={r} name={r} role={roles.find((x) => x.name === r)} />)}</span> : <Pill>no role</Pill>}</TableCell>
                  <TableCell className="whitespace-normal align-top text-text-2">
                    {typeof how === "string" ? how : (
                      <div className="flex flex-col items-start gap-1">
                        {how.map((run) => (
                          <React.Fragment key={run.word}>
                            {RUN_OUTCOME[run.word]
                              ? <OutcomeChip outcome={RUN_OUTCOME[run.word]} />
                              : <Chip tone={run.word === "unknown" ? "unknown" : "plain"}>{run.word}</Chip>}
                            {(run.sets.length > 0 || run.roles.length > 0) && (
                              <span className="flex flex-wrap items-center gap-1 text-caption leading-snug text-muted-foreground" data-policy-sets>
                                {run.sets.map((s) => <Tag key={s} icon={KIND_ICON["policy-set"]}>{s}</Tag>)}
                                {run.roles.length > 0 && <span className="font-mono">{"for " + run.roles.join(", ")}</span>}
                              </span>
                            )}
                          </React.Fragment>
                        ))}
                      </div>
                    )}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </div>
      {(!reachReadable || !policyReadable) && <p className="mt-1.5 text-caption text-muted-foreground" data-reach-note>{!reachReadable ? REACH_NOT_READABLE : POLICY_NOT_READABLE}</p>}
    </div>
  );
}

// ManifestTab shows the app.yaml as installed and names the change path:
// the Change buttons for a stored manifest they can edit, with the file
// that proposes drafts for a server a file names, and the install command
// for a row that carries none, whose Overview has no Change button either.
// A REST API server's path is its Tools tab and its Change buttons, named
// only while it has a stored manifest those can edit. A person who may not
// change the server reads the manifest alone.
function ManifestTab({ app, canChange }: { app: AppRow; canChange: boolean }) {
  const yaml = app.manifest ? manifestYAML(app.manifest) : null;
  const file = app.file ? fileParts(app.file) : null;
  return (
    <section>
      <div className="mb-1.5 flex items-center gap-2">
        <span className={CAPS}>app.yaml</span>
      </div>
      {yaml ? (
        <pre className="m-0 overflow-x-auto rounded-md border border-border bg-card px-4 py-3 font-mono text-caption leading-relaxed text-text-2">{yaml}</pre>
      ) : (
        <p className="rounded-md border border-border bg-card px-4 py-3 text-dense text-text-2">
          {NO_MANIFEST_LINE}
        </p>
      )}
      {!canChange ? null : runtimeOf(app) === "rest" ? (
        yaml ? <p className="mt-1.5 text-caption text-muted-foreground" data-change-path>{CHANGE_PATH_REST}</p> : null
      ) : file && yaml ? (
        <p className="mt-1.5 text-caption text-muted-foreground" data-change-path>{"Change it on Overview. An edit of " + file.base + (file.dir ? " in " + file.dir : "") + " proposes a draft."}</p>
      ) : yaml ? (
        <p className="mt-1.5 text-caption text-muted-foreground" data-change-path>{"To change it, use the Change buttons on Overview. "}<code className={CODE}>{"strazactl apps install -f " + app.name + ".yaml"}</code>{" does the same from a file you keep."}</p>
      ) : (
        <p className="mt-1.5 text-caption text-muted-foreground" data-change-path>{"To change it, edit its file and run "}<code className={CODE}>{"strazactl apps install -f " + app.name + ".yaml"}</code>{"."}</p>
      )}
    </section>
  );
}

// tolerated answers a list read, or the empty value with false when the
// server refused it for lack of an area grant; any other failure stays.
async function tolerated<T>(p: Promise<T>, empty: T): Promise<[T, boolean]> {
  try {
    return [await p, true];
  } catch (e) {
    if ((e as ApiError).status === 403) return [empty, false];
    throw e;
  }
}

// missingState tells a server this account does not administer from one
// that does not exist. strazad lists a server admin's own servers only, so
// a server outside the list is asked through its logs route, a read every
// admin of it may make: a 403 carries the refusal naming the admin role
// and the panel shows that sentence, anything else is not found.
async function missingState(id: string): Promise<State> {
  const areas = adminAreas();
  if (areas === null || areas.apps) return { kind: "missing" };
  try {
    await appLogs(id);
    return { kind: "missing" };
  } catch (e) {
    const err = e as ApiError;
    return err.status === 403 ? { kind: "locked", message: err.message } : { kind: "missing" };
  }
}

// ServerPage is one MCP server's page at /console/servers/<id>/<tab>: the
// head with every action, the status in words, and the four tabs, with
// Overview the default. The Change sheet for one Overview card opens over it.
export function ServerPage({ id, tab }: Props) {
  const [state, setState] = React.useState<State>({ kind: "loading" });
  const [busy, setBusy] = React.useState<Busy>(null);
  const [ask, setAsk] = React.useState<"pause" | "remove" | null>(null);
  const [problem, setProblem] = React.useState<Problem | null>(null);
  const [testOpen, setTestOpen] = React.useState(false);
  const [sheet, setSheet] = React.useState<ChangeWhich | null>(null);
  // account is the account of a pasted key the Credential sheet opens with,
  // and live hears whether its change was published before the sheet closed.
  const [account, setAccount] = React.useState<{ fill: Record<string, string>; live: (yes: boolean) => void } | null>(null);
  const [upstreamTimeout, setUpstreamTimeout] = React.useState<number | null>(null);
  const [remoteRps, setRemoteRps] = React.useState<number | null>(null);
  const [, tick] = React.useState(0);
  // audits counts the audit reads started, so an answer fills Last call
  // only while no later load has started its own. A load whose lists fail
  // starts none and leaves the earlier read to fill it.
  const audits = React.useRef(0);
  const current: Tab = (TABS as readonly string[]).includes(tab || "") ? (tab as Tab) : "overview";

  const load = React.useCallback(async () => {
    setState((s) => (s.kind === "ready" ? s : { kind: "loading" }));
    try {
      // The tools list is an apps-area read that a server admin holds no
      // grant for, so a 403 on it leaves the page standing on the row's own
      // tool list and says the Policy column is not readable. The bindings
      // list answers a server admin with the rows of their own servers, so
      // the Tools tab still says which roles reach each tool and the Roles
      // tab still reads what each role covers. A 403 on it says the reach
      // is not readable.
      // The roles list is read the same way: a server admin's answer holds
      // the roles their own servers own, and the Roles tab shows this
      // server's.
      const [apps, [tools, toolsRead], [bindings, bindingsRead], [roles]] = await Promise.all([
        listApps(), tolerated<ToolRow[]>(listTools(), []), tolerated<BindingRow[]>(listBindings(), []), tolerated<RoleRow[]>(listRoles(), []),
      ]);
      const app = apps.find((a) => a.id === id);
      if (!app) { setState(await missingState(id)); return; }
      // The page opens on the four lists. The audit read can take seconds
      // on a large trail, so Last call says it is reading, or keeps the one
      // the page shows of this server until the new read answers.
      setState((s) => ({
        kind: "ready", problem: null, lastRead: new Date(),
        data: { app, tools, bindings, bindingsRead, roles, toolsRead, last: s.kind === "ready" && s.data.app.id === app.id ? s.data.last : { kind: "reading" } },
      }));
      const mine = ++audits.current;
      // The banner says the chain was not read, or not readable by this
      // account when the audit area refused it.
      const fill = (last: LastCall) => {
        if (audits.current === mine) setState((s) => (s.kind === "ready" && s.data.app.id === app.id ? { ...s, data: { ...s.data, last } } : s));
      };
      void listAudit("q=" + encodeURIComponent(app.name) + "&order=desc&limit=100").then((rows) => lastCallOf(rows, app.name)).then(
        fill, (e) => fill((e as ApiError).status === 403 ? { kind: "closed" } : { kind: "unread" }),
      );
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      const message = err.unreachable
        ? "The server could not be read because Straza did not answer. Check that it is running, then reload."
        : "The server could not be read: " + err.message + ". Reload to try again.";
      setState((s) => (s.kind === "ready" ? { ...s, problem: message } : { kind: "error", message }));
    }
  }, [id]);

  React.useEffect(() => { void load(); }, [load]);
  // The Credential tab folded into Overview; an old link to it lands there
  // without leaving the old address in the back stack.
  React.useEffect(() => {
    if (tab === "credential") navigate("servers", [id, "overview"], true);
  }, [id, tab]);
  // The server-wide per-call timeout and the remote rate limit name the
  // defaults a manifest without its own falls back to. A config the session
  // may not read leaves them unnamed rather than failing the page.
  React.useEffect(() => {
    let alive = true;
    getConfig().then(
      (c) => { if (alive) { setUpstreamTimeout(c?.apps?.upstream_timeout_seconds || null); setRemoteRps(c?.apps?.default_remote_rps || null); } },
      () => { /* the cards name both defaults without a number */ },
    );
    return () => { alive = false; };
  }, []);
  // The objects answer feeds the setup card and the listing credential row
  // on Overview, and the tab of a pinned type carries the size of the list
  // the API holds, as the Tools tab carries its count. A failed read leaves
  // the count, the card and the row off.
  const pinnedType = state.kind === "ready" ? state.data.app.manifest?.straza?.objects?.type || "" : "";
  const objects = useObjectsRead(id, state.kind === "ready" && !!state.data.app.manifest, pinnedType);
  const objectCount = pinnedType && objects.answer ? objects.answer.total : null;
  React.useEffect(() => {
    const t = setInterval(() => tick((n) => n + 1), 30000);
    return () => clearInterval(t);
  }, []);

  // refuse words a write the server refused or that never reached it, for
  // the block above the tabs and the toast that stays until closed. The
  // block heads an unreachable sentence with didNotRun, and the toast
  // carries that heading itself.
  const refuse = (subject: string, err: ApiError) => {
    if (err.status === 401) return;
    if (storedNotLoaded(err)) {
      setProblem({ subject, unreachable: false, sentence: err.message, stored: true });
      notify.warn(err.message);
      return;
    }
    const sentence = err.unreachable ? "Straza did not answer. Check the connection, then try again."
      : err.status === 404 ? subject + " refused: Straza no longer knows this MCP server. Reload the list."
        : subject + " refused: " + err.message.replace(/\.$/, "") + ".";
    setProblem({ subject, unreachable: err.unreachable, sentence });
    notify.failed(err.unreachable ? didNotRun(subject) + " " + sentence : sentence);
  };

  // A recheck answer carries the probe fields but not reached_by, so only
  // those move over, the way the sheet merges them.
  const merge = (view: AppRow) => setState((s) => (s.kind === "ready"
    ? { ...s, data: { ...s.data, app: { ...s.data.app, status: view.status, detail: view.detail, tools: view.tools, last_probe_at: view.last_probe_at, last_healthy_at: view.last_healthy_at, status_since: view.status_since } } }
    : s));

  const act = async (what: Exclude<Busy, null>, subject: string, fn: (app: AppRow) => Promise<void>) => {
    if (busy || state.kind !== "ready") return;
    setBusy(what);
    setProblem(null);
    try {
      await fn(state.data.app);
    } catch (e) {
      refuse(subject, e as ApiError);
    } finally {
      setBusy(null);
    }
  };
  const recheck = () => act("recheck", "Recheck", async (app) => {
    const view = await recheckApp(app.id);
    merge(view);
    const said = probeSay(view);
    notify[said.tone](said.text);
  });
  const pause = () => act("pause", "Pause", async (app) => {
    await disableApp(app.id);
    notify.ok(app.name + " is paused. Its tools left every session's list.");
    await load();
  });
  const enable = () => act("enable", "Enable", async (app) => {
    await enableApp(app.id);
    notify.ok(app.name + " is enabled. " + (runtimeOf(app) === "rest" ? ENABLE_REST : "Straza starts it and checks it now."));
    await load();
  });
  // Remove server publishes an App removal through the drafts, so the
  // publish asks for the server's name typed, and Save
  // draft adds the removal to the person's working draft.
  const name = state.kind === "ready" ? state.data.app.name : id;
  const remover = useDraftSave({ name, title: removeTitle(name), toast: removedToast(name), onPublished: () => navigate("servers") });
  const removal = [{ kind: "App" as const, name, op: "remove" as const, doc: "" }];

  if (state.kind === "loading") return <PageHead label={id} crumbs={[{ label: route.label, to: "servers" }]} title="MCP server" description="Reading the server from Straza." />;
  if (state.kind === "error") {
    return (
      <>
        <PageHead label={id} crumbs={[{ label: route.label, to: "servers" }]} title="MCP server" description="" />
        <div className="flex flex-col items-start gap-3 px-6 py-5">
          <FetchError subject="MCP server" detail={state.message} />
          <Button variant="outline" size="sm" onClick={() => void load()}>Reload</Button>
        </div>
      </>
    );
  }
  if (state.kind === "locked") {
    return (
      <>
        <PageHead label={id} crumbs={[{ label: route.label, to: "servers" }]} title={id} description="" />
        <EmptyState icon={LockIcon} title={lockedServerTitle(id)} action={<Button variant="outline" onClick={() => navigate("servers")}>Open MCP servers</Button>}>
          {cap(state.message.replace(/\.?$/, "."))}
        </EmptyState>
      </>
    );
  }
  if (state.kind === "missing") {
    return (
      <>
        <PageHead label={id} crumbs={[{ label: route.label, to: "servers" }]} title="Not found" description="" />
        <EmptyState icon={ServerOffIcon} title="No server has this id." action={<Button variant="outline" onClick={() => navigate("servers")}>Open MCP servers</Button>}>
          {"It was removed or the link is old."}
        </EmptyState>
      </>
    );
  }

  const { app, tools, bindings, last } = state.data;
  const status = app.status || "unknown";
  const stopped = status === "stopped" || status === "failed";
  // The row's own reached_by stands in when the bindings list was not
  // readable, so the banner never claims no role reaches a reached server.
  const reach = state.data.bindingsRead
    ? bindings.filter((b) => b.app === app.name).map((b) => b.role).filter((r, i, xs) => xs.indexOf(r) === i).sort()
    : [...(app.reached_by || [])].sort();
  const toolNames = tools.filter((t) => t.app === app.name).map((t) => t.name);
  const names = toolNames.length ? toolNames : app.tools || [];
  const others = (me: Busy) => busy !== null && busy !== me;
  // Test a call runs policy simulate, the policy area, so the door is
  // offered only to a session whose standing reaches that area.
  const areas = adminAreas();
  const canTest = areas === null || !!areas.policy;
  // A session that may write the apps area is the global admin of every
  // server: it reaches the roles of any server and may widen a role holders
  // were certified on, which the server's own admin may not.
  const globalAdmin = mayWrite("apps");
  // Removal stays with a global admin, because it also deletes the office:
  // a server admin pauses their server and never removes it.
  const canRemove = globalAdmin;
  // The Change doors, Pause, Recheck and Enable stay off for a session that
  // only reads this server.
  const canChange = mayChange(app);
  // A REST API server's Tools tab opens its Change tools sheet, which only
  // a global admin may use. Every other kind's opens the Settings sheet.
  const kind = runtimeOf(app);
  const toolsHeld = !!app.manifest && canChange && addressAndToolsHeld(kind, globalAdmin);
  const changeTools = !app.manifest || !canChange || toolsHeld ? null : () => setSheet(kind === "rest" ? "tools" : "settings");
  const ownedRoles = state.data.roles.filter((r) => r.server === app.name);
  const pinned = app.manifest?.straza?.objects;
  const shown = current === "objects" && !pinned ? "overview" : current;
  const yaml = app.manifest ? manifestYAML(app.manifest) : null;
  const download = () => { if (yaml) downloadText(app.name + ".yaml", yaml, "application/yaml"); };
  const recheckButton = (primary: boolean) => (
    <Button variant={primary ? "default" : "outline"} onClick={recheck} disabled={others("recheck")} aria-busy={busy === "recheck" || undefined}>
      <RefreshCwIcon className={busy === "recheck" ? "animate-spin" : ""} /> Recheck
    </Button>
  );
  const actions = (
    <>
      {canRemove && (
        <Button variant="outline" className="border-danger text-danger hover:bg-danger-bg" onClick={() => setAsk("remove")} disabled={busy !== null || remover.busy !== null} aria-busy={remover.busy !== null || undefined}>
          {remover.busy !== null && <Loader2Icon className="animate-spin" />} Remove server
        </Button>
      )}
      {canChange && !stopped && (
        <Button variant="outline" onClick={() => setAsk("pause")} disabled={others("pause")} aria-busy={busy === "pause" || undefined}>
          {busy === "pause" && <Loader2Icon className="animate-spin" />} Pause
        </Button>
      )}
      {canTest && <Button variant="outline" onClick={() => setTestOpen(true)} disabled={busy !== null}>Test a call</Button>}
      <Button variant="outline" onClick={download} aria-disabled={!yaml || undefined} title={yaml ? undefined : "There is no stored manifest to download."}>
        <DownloadIcon /> Download app.yaml
      </Button>
      {!canChange ? null : stopped ? (
        <>
          {recheckButton(false)}
          <Button onClick={enable} disabled={others("enable")} aria-busy={busy === "enable" || undefined}>
            {busy === "enable" && <Loader2Icon className="animate-spin" />} Enable
          </Button>
        </>
      ) : recheckButton(true)}
    </>
  );

  return (
    <>
      <div className="contents [&_h1]:font-mono">
        <PageHead
          label={app.name}
          crumbs={[{ label: route.label, to: "servers" }]}
          tile={<KindTile kind="server" size="lg" />}
          description={app.manifest?.metadata?.description || ""}
          actions={actions}
        />
      </div>
      <div className="flex flex-col gap-4 px-6 py-5">
        {state.problem && <FetchError subject="MCP server" detail={state.problem} lastRead={state.lastRead} />}
        <Banner app={app} reach={reach} roles={state.data.roles} last={last} reachReadable={state.data.bindingsRead} />
        {remover.note && <SaveNoteLine note={remover.note} />}
        {problem && (problem.stored ? <StoredNote said={problem.sentence} /> : problem.unreachable
          ? <FetchError subject={problem.subject} heading={didNotRun(problem.subject)} detail={problem.sentence} />
          : <RefusedError subject={problem.subject} message={cap(problem.sentence.slice(problem.subject.length + " refused: ".length))} />)}
        <ObjectsReadContext.Provider value={objects}>
        <Tabs value={shown} onValueChange={(v) => navigate("servers", [id, v], true)}>
          <div className="flex items-center border-b border-border">
            <TabsList variant="line">
              <TabsTrigger value="overview">Overview</TabsTrigger>
              <TabsTrigger value="tools">Tools <span className="font-mono text-caption leading-4 text-muted-foreground">{names.length}</span></TabsTrigger>
              {pinned && <TabsTrigger value="objects">{cap(pinned.plural || pinned.type + "s")}{objectCount !== null && <> <span className="font-mono text-caption leading-4 text-muted-foreground">{objectCount}</span></>}</TabsTrigger>}
              <TabsTrigger value="roles">{TAB_ROLES} <span className="font-mono text-caption leading-4 text-muted-foreground">{ownedRoles.length}</span></TabsTrigger>
              <TabsTrigger value="activity">Activity</TabsTrigger>
              <TabsTrigger value="manifest">Manifest</TabsTrigger>
            </TabsList>
          </div>
          <TabsContent value="overview"><SetupCard app={app} read={objects} toolCount={names.length} onPublished={() => void load()} /><ServerOverview app={app} upstreamTimeout={upstreamTimeout} remoteRps={remoteRps} onInspectAccess={() => navigate("servers", [id, "tools"], true)} onTest={canTest ? () => setTestOpen(true) : undefined} globalAdmin={globalAdmin} onChange={canChange ? setSheet : null} onRefused={(err) => refuse("Secret", err)} onUseAccount={(k) => new Promise((live) => { setAccount({ fill: { [k.key]: k.account }, live }); setSheet("credential"); })} /></TabsContent>
          <TabsContent value="tools"><ToolsTab app={app} tools={tools} bindings={bindings} roles={state.data.roles} reachReadable={state.data.bindingsRead} policyReadable={state.data.bindingsRead && state.data.toolsRead} ownAdmin={canChange && !globalAdmin} onChange={changeTools} held={toolsHeld ? ONLY_GLOBAL_REST : ""} /></TabsContent>
          {pinned && <TabsContent value="objects"><React.Suspense fallback={null}><ServerObjects app={app} roles={state.data.roles} /></React.Suspense></TabsContent>}
          <TabsContent value="roles"><ServerRolesTab app={app} roles={ownedRoles} tools={tools} bindings={state.data.bindingsRead ? bindings : null} globalAdmin={globalAdmin} onChanged={() => void load()} /></TabsContent>
          <TabsContent value="activity"><ServerActivity app={app} /></TabsContent>
          <TabsContent value="manifest"><ManifestTab app={app} canChange={canChange} /></TabsContent>
        </Tabs>
        </ObjectsReadContext.Provider>
      </div>

      <TestACall open={testOpen} onOpenChange={setTestOpen} app={{ id: app.id, name: app.name }} tools={names} />

      {sheet && (
        <React.Suspense fallback={null}>
          <ChangeSheet app={app} which={sheet} tools={names} upstreamTimeout={upstreamTimeout} remoteRps={remoteRps} fill={account?.fill} onClose={() => { setSheet(null); account?.live(false); setAccount(null); }} onSaved={() => { setSheet(null); void load(); account?.live(true); setAccount(null); }} />
        </React.Suspense>
      )}

      <AlertDialog open={ask === "pause"} onOpenChange={(open) => { if (!open) setAsk(null); }}>
        <AlertDialogContent className="sm:max-w-[560px]">
          <AlertDialogHeader>
            <AlertDialogTitle>{"Pause " + app.name + "?"}</AlertDialogTitle>
            <AlertDialogDescription>{runtimeOf(app) === "rest" ? PAUSE_REST : "Its tools leave every session's list and calls are denied until you enable it. Straza stops its process. A remote server keeps running on its own host."}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={pause}>Pause server</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={ask === "remove"} onOpenChange={(open) => { if (!open) setAsk(null); }}>
        <AlertDialogContent className="sm:max-w-[560px]">
          <AlertDialogHeader>
            <AlertDialogTitle>{"Remove " + app.name + "?"}</AlertDialogTitle>
            <AlertDialogDescription>
              {reach.length
                ? <>{"Its access rows for "}<b className="font-semibold text-foreground">{reach.join(", ")}</b>{REMOVE_DELETES}</>
                : REMOVE_NO_ROLE}
              {REMOVE_RULES_STAY}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <Button variant="outline" onClick={() => { setAsk(null); void remover.saveDraft(removal); }}>{SAVE_DRAFT}</Button>
            <AlertDialogAction className={DANGER_FILL} onClick={() => void remover.saveAndPublish(removal)}>{REMOVE_OPEN}</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      {remover.dialog}
    </>
  );
}
