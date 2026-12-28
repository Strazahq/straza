import * as React from "react";
import { Button } from "@/components/ui/button";
import { FetchError } from "@/components/error-state";
import { ListBar, ListTabs } from "@/components/transcripts/lists-bar";
import { type Capture, ExactDialog, type Facts, ListsHead, PersonHead, SessionDialog } from "@/components/transcripts/lists-head";
import { type Answer, type Ask, useNarrow, useSlots } from "@/components/transcripts/lists-read";
import { GroupTable, PeopleTable, TalkTable } from "@/components/transcripts/lists-table";
import { Reader } from "@/components/transcripts/reader";
import { captureConfig } from "@/lib/api";
import { type Conversation, type ConversationGroup, type ConversationUser, type Had, listRecorded, listRecordedGroups, listRecordedUsers } from "@/lib/conversations";
import { navigate } from "@/lib/router";
import { adminAreas } from "@/lib/session";
import { cutID } from "@/lib/session-words";
import { useTimeZone } from "@/lib/timezone";
import {
  ALL_CONVERSATIONS, HAD_WORD, INDEXING, LOAD_MORE, NOBODY, NOTHING, NO_MATCH, NO_NAME, NO_TEXT, OPEN_POLICIES, SUBJECT_GROUPS, SUBJECT_PEOPLE, SUBJECT_TALKS, footWords, missingLine, searchInstead,
} from "@/lib/transcript-list-words";
import {
  type View, clearSearch, groupColumns, groupView, keyOf, peopleColumns, personView, questionOf, rightsOf, showTab, sinceOf, sortBy, startView, tagsOf, talkColumns, totalsFilter, totalsKey, turnOrder,
} from "@/lib/transcript-lists";
import { READING_LIST, SEARCHING } from "@/lib/transcript-words";
import { cn } from "@/lib/utils";

const TICK_MS = 30000;

// Place is what an address of the screen shows: the lists, one user's
// conversations, or one conversation in the reader.
type Place = { kind: "lists" } | { kind: "user" | "read"; id: string };
const placeOf = (rest: string[]): Place =>
  rest[0] === "user" ? (rest[1] ? { kind: "user", id: rest[1] } : { kind: "lists" }) : rest[0] ? { kind: "read", id: rest[0] } : { kind: "lists" };

// An entry of the browser's history that a list opened says which list: the
// id of the user, or "" for the lists. The way back on the page then goes
// back in the history, as the browser's own button does, and a reader that
// comes back through the history stands beside the list it was opened from.
const FROM = "transcriptsFrom";
const openedFrom = (): string | null => {
  const s = window.history.state as Record<string, unknown> | null;
  return s && typeof s[FROM] === "string" ? s[FROM] : null;
};
function go(rest: string[], from: string) {
  navigate("transcripts", rest);
  window.history.replaceState({ [FROM]: from }, "");
}
// swap shows another conversation in the entry that the reader has. The
// entry before it stays, so what is known about that one stays as well.
function swap(id: string) {
  const state: unknown = window.history.state;
  navigate("transcripts", [id], true);
  window.history.replaceState(state, "");
}
function back(to: string) {
  if (openedFrom() === to) window.history.back();
  else navigate("transcripts", to ? ["user", to] : []);
}

// own reads what all keeps under a name out of the address, which can be one
// that every object has, such as constructor.
const own = <T,>(all: Record<string, T>, name: string): T | undefined => (Object.hasOwn(all, name) ? all[name] : undefined);

type Totals = { people?: number; conversations?: number; indexing?: boolean };
const userID = (u: ConversationUser) => u.user_id;
const talkID = (c: Conversation) => c.id;

// Transcripts is the frame of the recorded conversations: the lists, the
// page of one user, and the reader beside the list it was opened from. It
// stays mounted across these addresses and keeps what each list was set to,
// its rows and its scroll place, so the way back shows the list as it was.
export function Transcripts({ rest }: { rest: string[] }) {
  const [rights] = React.useState(() => rightsOf(adminAreas()));
  const zone = useTimeZone();
  const narrow = useNarrow();
  const root = React.useRef<HTMLDivElement>(null);
  const [now, setNow] = React.useState(Date.now);
  React.useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(t);
  }, []);

  const path = rest.slice(0, 2).join("/");
  const place = placeOf(rest);
  const reading = place.kind === "read";
  const lastList = React.useRef("");
  // whose is the user whose list is shown or stands beside the reader, and
  // "" for the lists. It changes with the address alone.
  const whose = React.useMemo(() => (place.kind === "user" ? place.id : place.kind === "read" ? openedFrom() ?? lastList.current : ""), [path]); // eslint-disable-line react-hooks/exhaustive-deps
  lastList.current = whose;

  // A conversation opened by its address stands beside all conversations.
  const [views, setViews] = React.useState<Record<string, View>>(() => ({ "": reading ? showTab(startView(rights), "conversations") : startView(rights) }));
  const kept = own(views, whose) || personView(whose, null, "");
  const view = reading ? showTab(kept, "conversations") : kept;
  const change = (next: (v: View) => View) => setViews((all) => ({ ...all, [whose]: next(own(all, whose) || personView(whose, null, "")) }));

  const [capture, setCapture] = React.useState<Capture>({ config: null, failed: false });
  const readCapture = () => void captureConfig().then((c) => setCapture({ config: c?.capture || {}, failed: false }), () => setCapture({ config: null, failed: true }));
  React.useEffect(readCapture, []);

  // ---- the reads ----
  // round counts the clicks on Reload, which reads again what is read once.
  const [round, setRound] = React.useState(0);
  const key = keyOf(view, zone);
  const question = questionOf(view, "");
  const since = () => sinceOf(view.days, Date.now(), zone);
  const onLists = place.kind === "lists";

  const forTotals = totalsKey(view, zone);
  const [totals, setTotals] = React.useState<Record<string, Totals>>({});
  const learn = (a: Awaited<ReturnType<typeof listRecordedUsers>>) => setTotals((all) => ({ ...all, [forTotals]: { people: a.counts?.all, conversations: a.conversations, indexing: a.indexing } }));
  // The start of Agents and people answers the numbers of both tabs. Every
  // other list knows its own at most, so those are read beside it, once for
  // each set of filters and from the same start of the days.
  const answersTotals = question.list === "users" && !view.had && !view.text;

  const page = <R,>(a: { items: R[]; next_cursor?: string }): Answer<R> => ({ rows: a.items || [], next: a.next_cursor || "" });
  const usersAsk: Ask<ConversationUser> | null = question.list !== "users" ? null : {
    key, since, subject: SUBJECT_PEOPLE, id: userID,
    read: async (from, cursor) => {
      const a = await listRecordedUsers({ ...question.query, since: from, cursor });
      if (answersTotals && !cursor) learn(a);
      return { ...page(a), counts: a.counts, indexing: a.indexing };
    },
  };
  const groupsAsk: Ask<ConversationGroup> | null = question.list !== "groups" ? null : {
    key, since, subject: SUBJECT_GROUPS, id: (g) => g.name + "/" + (g.kind || ""),
    read: async (from) => {
      const a = await listRecordedGroups(question.by, { ...question.query, since: from });
      return { ...page(a), total: a.total };
    },
  };
  const talksAsk: Ask<Conversation> | null = question.list !== "conversations" ? null : {
    key, since, subject: SUBJECT_TALKS, id: talkID,
    read: async (from, cursor) => {
      const a = await listRecorded({ ...question.query, since: from, cursor });
      return { ...page(a), counts: a.counts, indexing: a.indexing };
    },
  };
  const talksName = whose ? "user/" + whose : "all";
  const users = useSlots("users", usersAsk);
  const groups = useSlots("groups", groupsAsk);
  const talks = useSlots(talksName, talksAsk);
  const shown = question.list === "users" ? { ...users, name: "users" } : question.list === "groups" ? { ...groups, name: "groups" } : { ...talks, name: talksName };
  const { loaded, busy, problem } = shown.slot;

  const numbers = useSlots<never>("totals", onLists && !answersTotals && !totals[forTotals] ? {
    key: round + forTotals, since: shown.since, subject: "", id: String,
    read: async (from) => { learn(await listRecordedUsers({ ...totalsFilter(view, from), limit: 1 })); return { rows: [], next: "" }; },
  } : null);
  // The numbers of the filters before stand until the new ones are read.
  const lastTotals = React.useRef<Totals>({});
  if (totals[forTotals]) lastTotals.current = totals[forTotals];
  const tabs = totals[forTotals] || (numbers.slot.problem ? {} : lastTotals.current);

  // Days are a filter as well, so an empty list with nothing else set does
  // not say that nothing is recorded. One read without the days does.
  const bare = onLists && !view.had && !view.text && !view.hash && !tagsOf(view).length;
  const bareEmpty = bare && loaded?.key === key && !loaded.rows.length;
  const any = useSlots<Conversation>("any", bareEmpty ? { key: "any" + round, since: () => "", subject: SUBJECT_TALKS, id: talkID, read: async () => page(await listRecorded({ limit: 1 })) } : null);
  const nothing = bareEmpty && !!any.slot.loaded && any.slot.loaded.key === "any" + round && !any.slot.loaded.rows.length;
  const askingAny = bareEmpty && !any.slot.problem && any.slot.loaded?.key !== "any" + round;

  // ---- whose list it is ----
  const [facts, setFacts] = React.useState<Record<string, Facts>>({});
  const unknown = own(facts, whose) ? "" : whose;
  React.useEffect(() => {
    if (!unknown) return;
    // The user's own row without the days says it, also when these days hold
    // nothing. A failed read leaves what the conversations say.
    const tell = (f: Facts) => setFacts((all) => ({ ...all, [unknown]: own(all, unknown) || f }));
    listRecordedUsers({ user: unknown, limit: 1 }).then((a) => tell(a.items[0] || {}), () => tell({}));
  }, [unknown]);
  const first = talks.slot.loaded?.rows[0];
  const told = own(facts, whose);
  const person: Facts | null = told && !told.username && first ? { username: first.username, kind: first.kind } : told || null;

  // ---- the steps ----
  // opened is the row that each list was left through, and places how far
  // each list was scrolled under which question.
  const opened = React.useRef<Record<string, string>>({});
  const places = React.useRef<Record<string, { key: string; top: number }>>({});
  const [readerRound, setReaderRound] = React.useState(0);

  const openUser = (u: ConversationUser, had?: Had) => {
    opened.current.users = u.user_id;
    const name = "user/" + u.user_id;
    talks.forget(name);
    delete opened.current[name];
    delete places.current[name];
    setFacts((all) => ({ ...all, [u.user_id]: u }));
    setViews((all) => ({ ...all, [u.user_id]: personView(u.user_id, view, had ?? view.had) }));
    go(["user", u.user_id], "");
  };
  const openTalk = (c: Conversation) => {
    opened.current[talksName] = c.id;
    if (reading) swap(c.id);
    else go([c.id], whose);
  };
  const reload = () => {
    readCapture();
    shown.reload();
    setTotals({});
    setRound((n) => n + 1);
    if (reading) setReaderRound((n) => n + 1);
  };

  const [dialog, setDialog] = React.useState<"" | "exact" | "session">("");
  const findExact = (hash: string) => {
    setDialog("");
    change((v) => ({ ...clearSearch(showTab(v, "conversations")), hash }));
    if (reading) back(whose);
  };
  const openSession = (id: string) => {
    setDialog("");
    if (reading) { swap(id); return; }
    change((v) => showTab(v, "conversations"));
    go([id], whose);
  };

  // Back on a list, the focus returns to the row that was opened. The router
  // moves it to the title in the same turn, so this runs right after.
  const wasPath = React.useRef(path);
  React.useEffect(() => {
    if (wasPath.current === path) return;
    wasPath.current = path;
    const id = reading ? "" : opened.current[shown.name];
    if (id) queueMicrotask(() => {
      const row = rowsIn(root.current).find((r) => r.dataset.row === id);
      row?.focus({ preventScroll: true });
      row?.scrollIntoView({ block: "nearest" });
    });
  }, [path]); // eslint-disable-line react-hooks/exhaustive-deps

  // A step that takes away what was clicked, such as a group or a tag, puts
  // the focus into the search field, where the arrow keys lead to the rows.
  const changeAndFind = (next: (v: View) => View) => {
    change(next);
    queueMicrotask(() => root.current?.querySelector<HTMLElement>("[data-list-search]")?.focus({ preventScroll: true }));
  };

  // Escape clears the search, then goes back. A menu or a dialog that it
  // closes has handled the key already. The reader has its own steps.
  const onEscape = React.useRef<() => void>(() => undefined);
  onEscape.current = () => {
    if (reading) return;
    if (view.typed || view.text || view.hash) change(clearSearch);
    else if (whose) back("");
  };
  React.useEffect(() => {
    const on = (e: KeyboardEvent) => { if (e.key === "Escape" && !e.defaultPrevented && !e.isComposing) onEscape.current(); };
    document.addEventListener("keydown", on);
    return () => document.removeEventListener("keydown", on);
  }, []);

  // The tables draw again only when their rows, their columns or the clock
  // change, so typing stays fast over a long list. Their handlers reach the
  // newest steps through one ref.
  const steps = React.useRef({ openUser, openTalk, change, changeAndFind });
  steps.current = { openUser, openTalk, change, changeAndFind };
  const on = React.useMemo(() => ({
    user: (u: ConversationUser, had?: Had) => steps.current.openUser(u, had),
    talk: (c: Conversation) => steps.current.openTalk(c),
    group: (g: ConversationGroup, had: Had) => steps.current.changeAndFind((v) => groupView(v, g, had)),
    sort: (by: View["sort"]) => steps.current.change((v) => sortBy(v, by)),
    order: () => steps.current.change(turnOrder),
  }), []);
  const columns = React.useMemo(() => ({ users: peopleColumns(rights, narrow), groups: groupColumns(rights, narrow), all: talkColumns(rights, narrow, false), person: talkColumns(rights, narrow, true) }), [rights, narrow]);

  const search = view.hash ? "" : view.text;
  const total = view.hash || (view.tab === "conversations" && view.text) || !loaded?.counts ? null : loaded.counts[view.had || "all"] ?? null;
  const more = !!loaded?.next && loaded.key === key;

  const framed = (body: React.ReactNode) => (
    <Frame ref={root}>
      <ListsHead capture={capture} onReload={reload} onExact={() => setDialog("exact")} onSession={() => setDialog("session")} />
      {body}
      {dialog === "exact" && <ExactDialog onFind={findExact} onClose={() => setDialog("")} />}
      {dialog === "session" && <SessionDialog onOpen={openSession} onClose={() => setDialog("")} />}
    </Frame>
  );

  if (reading) {
    const rows = talks.slot.loaded?.rows || [];
    const row = rows.find((c) => c.id === place.id);
    return framed(
      <div className="flex min-h-0 flex-1 flex-col">
        <Reader
          key={readerRound} id={place.id} search={search} hit={row?.hit || null}
          list={{
            title: whose ? person?.username || first?.username || cutID(whose) : ALL_CONVERSATIONS,
            tags: [view.had && HAD_WORD[view.had], search && "“" + search + "”", ...tagsOf(view).map((t) => t.value)].filter(Boolean),
            rows, total, more, busy: busy !== "", onMore: talks.more, onBack: () => back(whose), onOpen: openTalk,
          }}
        />
      </div>,
    );
  }

  const indexing = rights.audit && (question.list === "groups" ? tabs.indexing : loaded?.indexing);
  const missing = missingLine(rights);
  const s3 = capture.config?.body_store === "s3";
  const sameRows = loaded?.key === key;
  const searching = busy !== "" && question.list === "conversations" && !!(view.text || view.hash);
  const what = question.list === "users" ? "people" : question.list === "groups" ? question.by : "conversations";
  const rowsShown = loaded?.rows.length || 0;
  const footTotal = question.list === "groups" ? groups.slot.loaded?.total ?? null : total;

  let table: React.ReactNode = null;
  if (question.list === "users" && users.slot.loaded) table = <PeopleTable columns={columns.users} now={now} rows={users.slot.loaded.rows} sort={view.sort} order={view.sortOrder} onSort={on.sort} onOpen={on.user} />;
  if (question.list === "groups" && groups.slot.loaded) table = <GroupTable key={question.by} columns={columns.groups} now={now} rows={groups.slot.loaded.rows} by={question.by} whole={groups.slot.loaded.rows.length >= (groups.slot.loaded.total || 0)} onOpen={on.group} />;
  if (question.list === "conversations" && talks.slot.loaded) table = <TalkTable columns={whose ? columns.person : columns.all} now={now} rows={talks.slot.loaded.rows} q={sameRows ? search : ""} searched={!!(view.hash || view.text)} order={view.order} onSort={on.order} onOpen={on.talk} />;

  const empty = () => {
    if (askingAny) return null;
    if (nothing) return <Empty text={NOTHING}>{rights.policies && <Button variant="outline" size="sm" className="font-normal" onClick={() => navigate("policies")}>{OPEN_POLICIES}</Button>}</Empty>;
    if (question.list === "conversations") return <Empty text={view.hash || view.text ? NO_TEXT : NO_MATCH} />;
    // No name was found when no segment has a row. Else the segment is empty.
    const noName = view.text && !(question.list === "users" && users.slot.loaded?.counts?.all);
    if (!noName) return <Empty text={bare ? NO_MATCH : NOBODY} />;
    return <Empty text={NO_NAME}>{!s3 && <Button variant="outline" size="sm" className="font-normal" onClick={() => changeAndFind((v) => ({ ...showTab(v, "conversations"), had: "", typed: v.text, text: v.text }))}>{searchInstead(view.text)}</Button>}</Empty>;
  };

  return framed(
    <>
      {!nothing && (
        <div className="shrink-0 px-6">
          {place.kind === "user" ? <PersonHead id={place.id} facts={person} identity={rights.identity} onBack={() => back("")} /> : <ListTabs view={view} people={tabs.people} conversations={tabs.conversations} onChange={change} />}
          <ListBar key={whose + view.tab} view={view} since={shown.since} rights={rights} counts={loaded?.counts} s3={s3} onChange={change} onClear={changeAndFind} />
          {indexing && <p className="pb-3 text-caption text-muted-foreground" data-indexing>{INDEXING}</p>}
          {problem && <div className="pb-3"><FetchError subject="" detail={problem} lastRead={loaded?.at} /></div>}
          {searching && <p role="status" className="pb-3 text-caption text-muted-foreground">{SEARCHING}</p>}
        </div>
      )}
      <Scroller key={shown.name} name={shown.name} rows={loaded?.key || ""} places={places}>
        {!loaded && busy === "first" && !searching && <p className="px-3 py-3 text-muted-foreground">{READING_LIST}</p>}
        {loaded && (rowsShown
          ? <div className={cn(!sameRows && "opacity-60")} aria-busy={!sameRows && busy === "first"}>{table}</div>
          : sameRows && empty())}
        {loaded && rowsShown > 0 && (question.list !== "groups" || rowsShown < (footTotal || 0)) && (
          <div className="flex items-center gap-4 px-3 pt-4 text-muted-foreground tabular-nums">
            <span data-count>{footWords(what, rowsShown, footTotal, question.list === "users" ? users.slot.loaded?.rows[0]?.kind : undefined)}</span>
            {more && <Button variant="outline" size="sm" className="font-normal" disabled={busy !== ""} onClick={shown.more}>{LOAD_MORE}</Button>}
          </div>
        )}
        {missing && !nothing && <p className="px-3 pt-4 text-caption text-muted-foreground" data-missing>{missing}</p>}
      </Scroller>
    </>,
  );
}

const rowsIn = (root: HTMLElement | null) => [...(root?.querySelectorAll<HTMLElement>("tr[data-row]") || [])];

// Frame is the screen's place: the head on top and a body that scrolls on
// its own. The arrow keys walk the rows, and lead from the search field to
// the first one.
function Frame({ ref, children }: { ref: React.RefObject<HTMLDivElement | null>; children: React.ReactNode }) {
  const onKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const el = e.target as HTMLElement;
    if ((e.key !== "ArrowDown" && e.key !== "ArrowUp") || !el.matches("tr[data-row], [data-list-search]")) return;
    const rows = rowsIn(ref.current);
    const at = rows.indexOf(el);
    if (at < 0 && e.key === "ArrowUp") return;
    e.preventDefault();
    rows[Math.min(rows.length - 1, Math.max(0, at + (e.key === "ArrowDown" ? 1 : -1)))]?.focus();
  };
  return <div ref={ref} className="flex h-full min-h-0 flex-col bg-background text-dense" onKeyDown={onKeyDown}>{children}</div>;
}

// Scroller holds a table and its place. A list that comes back with the rows
// it was left with stands where it was left, and new rows start at the top.
function Scroller({ name, rows, places, children }: { name: string; rows: string; places: React.RefObject<Record<string, { key: string; top: number }>>; children: React.ReactNode }) {
  const box = React.useRef<HTMLDivElement>(null);
  React.useLayoutEffect(() => {
    const was = places.current[name];
    if (box.current) box.current.scrollTop = was && was.key === rows ? was.top : 0;
  }, [name, rows, places]);
  return <div ref={box} className="min-h-0 flex-1 overflow-auto px-6 pb-6" data-list={name} onScroll={(e) => { places.current[name] = { key: rows, top: e.currentTarget.scrollTop }; }}>{children}</div>;
}

const Empty = ({ text, children }: { text: string; children?: React.ReactNode }) => (
  <div className="flex h-3/5 min-h-40 flex-col items-center justify-center gap-4 px-6 text-center" data-empty-state>
    <p className="max-w-[72ch] text-body leading-6 text-text-2">{text}</p>
    {children}
  </div>
);
