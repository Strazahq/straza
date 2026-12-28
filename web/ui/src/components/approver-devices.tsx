import * as React from "react";
import type { ColumnDef } from "@tanstack/react-table";
import { ChevronRightIcon, Loader2Icon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button, DANGER_FILL } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { EnrollSheet } from "@/components/approver-enroll-sheet";
import { DataTable, plain } from "@/components/data-table";
import { EmptyState } from "@/components/empty-state";
import { FetchError, RefusedError } from "@/components/error-state";
import { HelpTip } from "@/components/help-tip";
import { Chip, Pill } from "@/components/chip";
import { DeviceState } from "@/components/device-state";
import { KIND_ICON, KindTile } from "@/components/kind-icon";
import { Segmented } from "@/components/segmented";
import { type ApiError, type ApproverDeviceRow, listApproverDevices, revokeApproverDevice } from "@/lib/api";
import { DEVICE_FILTERS, type DeviceFilter, canApprove, canConfirm, deviceMatches, deviceNeedsLook, devicePasses, deviceSeenAt, shortID } from "@/lib/approval-model";
import {
  BY_PUSH,
  CANCEL,
  DEVICE_CHIP,
  DEVICES_EMPTY_BODY,
  DEVICES_NO_MATCH,
  DEVICES_EMPTY_TITLE,
  DEVICES_LEGEND,
  DEVICES_PAGE,
  DEVICE_COLUMN,
  GROUP_BY_PERSON,
  LOAD_MORE,
  ATTESTATION_UNCHECKED,
  HARDWARE_KEY,
  KEY_HELP,
  MUST_CHECK,
  MUST_CHECK_LINE,
  NOT_ATTESTED,
  NOTIFIED_HELP,
  READING_DEVICES,
  REVOKE,
  REVOKE_DEVICE,
  REVOKE_HELP,
  SEARCH_DEVICES,
  SEEN_NEVER,
  STRIP_LABEL,
  SOFTWARE_BROWSER,
  SOFTWARE_KEY,
  SUBJECT_DEVICES,
  TABS,
  appWords,
  deviceName,
  groupDevices,
  hideDevices,
  isAttested,
  isHardware,
  isPhone,
  kindBadge,
  lastConfirmingLine,
  lastPhoneLine,
  matchWords,
  peopleWords,
  revokeBody,
  revokeEndedBody,
  revokeName,
  revokeTitle,
  revokeWaitingBody,
  revokedEndedToast,
  revokedToast,
  revokedWaitingToast,
  showDevices,
  shownWords,
} from "@/lib/approval-words";
import { cn } from "@/lib/utils";
import { notify } from "@/lib/notify";
import { readFailed, refused } from "@/lib/say";
import { absTime, agoWord } from "@/lib/words";

// DevicesTab is the approver devices tab: every enrolled phone and
// browser with its key posture and whether Straza can notify it, Revoke at
// the row end, and the Add a phone sheet the page head opens. A strip of
// counts above the table doubles as the filter, a search finds a person or
// a device, the table reads newest contact first fifty at a time, and
// Group by person folds it into one row per person. The rows are not
// doors: a device has no sheet, because the row already carries everything
// the server keeps.

const DANGER_BUTTON = "border-danger text-danger hover:bg-danger-bg hover:text-danger";
const SMALL = "text-caption leading-snug text-muted-foreground";
const POLL_MS = 15000;
// The Device column holds the chip of a device that waits to be allowed.
// The widths leave the Notified column the rest of a 1280 px page, which
// would be nothing at all with wider siblings. FLOOR keeps about 140 px for
// it in a narrow window, where the table scrolls inside its box.
const WIDTHS: Record<string, string> = { device: "232px", person: "200px", key: "150px", enrolled: "96px", seen: "96px", revoke: "88px" };
const FLOOR = "1006px";
// DEVICES_TAB is the tab's own label, which names its help icon.
const DEVICES_TAB = TABS.find((t) => t.key === "devices")?.label || "";
const LABELS: Record<string, string> = {
  device: DEVICE_COLUMN.device,
  person: DEVICE_COLUMN.person,
  key: DEVICE_COLUMN.key,
  enrolled: DEVICE_COLUMN.enrolled,
  seen: DEVICE_COLUMN.seen,
  notified: DEVICE_COLUMN.notified,
};

export type DevicesProps = {
  // addRequest is the page head's counter: Add a phone moves it, and the
  // tab opens the enrol sheet when it moves; its first value opens nothing.
  addRequest: number;
  // onChanged tells the page a device was revoked, so the count re-reads.
  onChanged: () => void;
};

type State =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "ready"; rows: ApproverDeviceRow[]; lastRead: Date; problem: string | null };

// personOf names whose device a row is, falling back to the identifier
// when the server answered no username.
const personOf = (d: ApproverDeviceRow) => d.username || shortID(d.user_id);

// revokeWords is what the revoke of a device does, as the dialog says it
// before and the toast after. Only a device that is allowed ever approved.
const revokeWords = (d: ApproverDeviceRow): { body: string; toast: string } => {
  const person = personOf(d);
  if (d.state === "pending") return { body: revokeWaitingBody(person), toast: revokedWaitingToast(deviceName(d)) };
  if (d.state === "ended") return { body: revokeEndedBody(person), toast: revokedEndedToast(person) };
  return { body: revokeBody(person), toast: revokedToast(person, deviceName(d)) };
};

// unconfirmedNext is the line under the revoke of a phone that leaves its
// person with no phone to allow a new device on, and "" for any other revoke.
// A phone that waits to be allowed is none yet.
const unconfirmedNext = (d: ApproverDeviceRow, all: ApproverDeviceRow[]) => {
  const others = all.filter((x) => x.id !== d.id && x.user_id === d.user_id && isPhone(x) && canApprove(x));
  if (!isPhone(d) || !canApprove(d) || others.some(canConfirm)) return "";
  return (others.length ? lastConfirmingLine : lastPhoneLine)(personOf(d));
};

export function DevicesTab({ addRequest, onChanged }: DevicesProps) {
  const [state, setState] = React.useState<State>({ kind: "loading" });
  const [ask, setAsk] = React.useState<ApproverDeviceRow | null>(null);
  const [refusal, setRefusal] = React.useState<string | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [adding, setAdding] = React.useState(false);
  const [filter, setFilter] = React.useState<DeviceFilter>("all");
  const [search, setSearch] = React.useState("");
  const [shown, setShown] = React.useState(DEVICES_PAGE);
  const [grouped, setGrouped] = React.useState(false);
  // closed is the set of folded people once the person touched one; before
  // that every person is folded, so a fleet opens as a list of people.
  const [closed, setClosed] = React.useState<Set<string> | null>(null);

  const load = React.useCallback(() => {
    listApproverDevices().then(
      (rows) => setState({ kind: "ready", rows: rows || [], lastRead: new Date(), problem: null }),
      (e: ApiError) => {
        if (e.status === 401) return;
        const message = readFailed(SUBJECT_DEVICES, e);
        // A failed read keeps the last table on screen behind the sentence.
        setState((s) => (s.kind === "ready" ? { ...s, problem: message } : { kind: "error", message }));
      },
    );
  }, []);

  // The list polls while the tab is looked at, since a phone enrols on its
  // own time and the operator watches this page for it to land.
  React.useEffect(() => {
    load();
    const t = setInterval(() => { if (document.visibilityState !== "hidden") load(); }, POLL_MS);
    return () => clearInterval(t);
  }, [load]);

  // The head owns the action and the tab owns the sheet, so the counter
  // moving is the request; its first value opens nothing.
  const seen = React.useRef(addRequest);
  React.useEffect(() => {
    if (seen.current === addRequest) return;
    seen.current = addRequest;
    setAdding(true);
  }, [addRequest]);

  const revoke = async (row: ApproverDeviceRow) => {
    setBusy(true);
    setRefusal(null);
    try {
      await revokeApproverDevice(row.id);
      notify.ok(revokeWords(row).toast);
      setAsk(null);
      load();
      onChanged();
    } catch (e) {
      const err = e as ApiError;
      if (err.status !== 401) setRefusal(refused(err));
    } finally {
      setBusy(false);
    }
  };

  const columns = React.useMemo<ColumnDef<ApproverDeviceRow>[]>(() => [
    {
      id: "device",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.device),
      cell: ({ row }) => (
        <span className="flex items-start gap-2">
          <KindTile kind={isPhone(row.original) ? "phone" : "browser"} />
          <span className="flex min-w-0 flex-col gap-0.5">
            <b className="whitespace-normal break-words font-semibold text-foreground" data-device-name>{deviceName(row.original)}</b>
            {/* A device that can approve is the normal row, and only the other two states get a chip. */}
            {!canApprove(row.original) && <DeviceState state={row.original.state} until={row.original.pending_until} />}
            <span className="flex flex-wrap items-center gap-1.5">
              <Pill data-device-kind={kindBadge(row.original)}>{kindBadge(row.original)}</Pill>
              {isPhone(row.original) && <Pill data-device-app={appWords(row.original)}>{appWords(row.original)}</Pill>}
            </span>
            <span className="font-mono text-caption text-muted-foreground">{shortID(row.original.id)}</span>
          </span>
        </span>
      ),
    },
    {
      id: "person",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.person),
      cell: ({ row }) => (
        <Tooltip>
          <TooltipTrigger asChild>
            <span className="block cursor-default truncate text-text-2" data-person>{personOf(row.original)}</span>
          </TooltipTrigger>
          <TooltipContent>{personOf(row.original)}</TooltipContent>
        </Tooltip>
      ),
    },
    {
      id: "key",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.key, KEY_HELP),
      cell: ({ row }) => <KeyCell device={row.original} />,
    },
    {
      id: "enrolled",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.enrolled),
      cell: ({ row }) => <Stamp iso={row.original.enrolled_at} />,
    },
    {
      id: "seen",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.seen),
      cell: ({ row }) => (row.original.last_seen
        ? <Stamp iso={row.original.last_seen} />
        : <span className="text-muted-foreground" data-last-seen={SEEN_NEVER}>{SEEN_NEVER}</span>),
    },
    {
      id: "notified",
      header: plain<ApproverDeviceRow>(DEVICE_COLUMN.notified, NOTIFIED_HELP),
      cell: ({ row }) => (row.original.push_routes > 0
        ? <span className="text-text-2" data-notified={BY_PUSH}>{BY_PUSH}</span>
        : canApprove(row.original) && (
          <span className="flex flex-col items-start gap-0.5 whitespace-normal">
            <Chip tone="warn" data-notified={MUST_CHECK}>{MUST_CHECK}</Chip>
            <span className={SMALL}>{MUST_CHECK_LINE}</span>
          </span>
        )),
    },
    {
      id: "revoke",
      header: plain<ApproverDeviceRow>(""),
      enableHiding: false,
      cell: ({ row }) => (
        <span className="flex justify-end">
          <Button
            variant="outline"
            size="sm"
            className={DANGER_BUTTON}
            aria-label={revokeName(deviceName(row.original))}
            onClick={(e) => { e.stopPropagation(); setRefusal(null); setAsk(row.original); }}
          >
            {REVOKE}
          </Button>
        </span>
      ),
    },
  ], []);

  // The sheet keeps one place in the tree through every state of the read,
  // so a code minted while a read was failing survives the recovery.
  const sheet = <EnrollSheet open={adding} onOpenChange={setAdding} onMinted={load} />;
  const all = state.kind === "ready" ? state.rows : [];
  // asked is the row the dialog is about as the list last read it, because a
  // device that waits can be allowed or denied while the dialog is open.
  const asked = ask && (all.find((d) => d.id === ask.id) || ask);
  const unconfirmed = asked ? unconfirmedNext(asked, all) : "";
  const now = Date.now();
  const counts = Object.fromEntries(DEVICE_FILTERS.map((f) => [f, all.filter((d) => devicePasses(d, f, now)).length])) as Record<DeviceFilter, number>;
  // The list is held whole, so the chips and the search narrow it here and
  // the newest contact reads first.
  const matching = all.filter((d) => devicePasses(d, filter, now) && deviceMatches(d, search)).sort((a, b) => deviceSeenAt(b) - deviceSeenAt(a));
  // The table groups consecutive rows, so the grouped view sorts by person
  // first and by contact within a person.
  const rows = grouped ? [...matching].sort((a, b) => personOf(a).localeCompare(personOf(b)) || deviceSeenAt(b) - deviceSeenAt(a)) : matching.slice(0, shown);
  const people = [...new Set(matching.map(personOf))];
  const collapsed = closed ?? new Set(people.length > 1 ? people : []);
  const toggleGroup = (key: string) => setClosed((c) => { const next = new Set(c ?? collapsed); if (next.has(key)) next.delete(key); else next.add(key); return next; });
  const groupHeader = (key: string, members: ApproverDeviceRow[]) => {
    const open = !collapsed.has(key);
    return (
      <button
        type="button"
        className="flex w-full items-center gap-2 px-2 py-1 text-left text-dense hover:bg-secondary/60"
        aria-expanded={open}
        aria-label={open ? hideDevices(key) : showDevices(key)}
        onClick={() => toggleGroup(key)}
      >
        <ChevronRightIcon className={cn("size-4 text-muted-foreground transition-transform", open && "rotate-90")} aria-hidden="true" />
        <b className="font-semibold text-foreground">{key}</b>
        <span className="text-muted-foreground">{groupDevices(members.length, members.filter((d) => deviceNeedsLook(d, now)).length)}</span>
      </button>
    );
  };

  const strip = (
    <div className="flex flex-wrap items-center gap-2">
      <Segmented
        label={STRIP_LABEL}
        value={filter}
        onChange={(f) => { setFilter(f); setShown(DEVICES_PAGE); }}
        options={DEVICE_FILTERS.map((f) => ({ value: f, label: DEVICE_CHIP[f], count: counts[f].toLocaleString("en"), "data-chip": f }))}
        data-devices-strip
      />
    </div>
  );
  const filters = (
    <>
      <Input id="devices-search" value={search} onChange={(e) => { setSearch(e.target.value); setShown(DEVICES_PAGE); }} placeholder={SEARCH_DEVICES} aria-label={SEARCH_DEVICES} className="h-9 w-full max-w-sm" />
      <label className="flex items-center gap-2 text-caption text-text-2">
        <Switch checked={grouped} onCheckedChange={(v) => setGrouped(!!v)} aria-label={GROUP_BY_PERSON} />
        {GROUP_BY_PERSON}
      </label>
      <HelpTip label={DEVICES_TAB} text={DEVICES_LEGEND} />
    </>
  );

  return (
    <div className="flex flex-col gap-4">
      {state.kind === "loading" && <p className="text-dense text-muted-foreground">{READING_DEVICES}</p>}
      {state.kind === "error" && <FetchError subject={SUBJECT_DEVICES} detail={state.message} />}
      {state.kind === "ready" && (
        <>
          {state.problem && <FetchError subject={SUBJECT_DEVICES} detail={state.problem} lastRead={state.lastRead} />}

          {all.length === 0 ? (
            <EmptyState icon={KIND_ICON.phone} title={DEVICES_EMPTY_TITLE}>{DEVICES_EMPTY_BODY}</EmptyState>
          ) : (
            <>
              {strip}
              <DataTable
                rows={rows}
                columns={columns}
                labels={LABELS}
                rowKey={(d) => d.id}
                rowName={(d) => deviceName(d)}
                dataAttr="data-device"
                filterBar={filters}
                count={() => (grouped ? peopleWords(people.length, matching.length) : matchWords(matching.length, all.length))}
                emptyText={DEVICES_NO_MATCH}
                widths={WIDTHS}
                minWidth={FLOOR}
                groups={grouped ? { key: personOf, header: groupHeader, collapsed } : undefined}
                foot={!grouped && matching.length > DEVICES_PAGE ? (
                  <div className="flex flex-wrap items-center justify-center gap-3">
                    <span className="text-caption text-muted-foreground" data-shown>{shownWords(Math.min(shown, matching.length), matching.length)}</span>
                    {shown < matching.length && <Button variant="outline" size="sm" onClick={() => setShown((n) => n + DEVICES_PAGE)}>{LOAD_MORE}</Button>}
                  </div>
                ) : undefined}
              />
            </>
          )}
        </>
      )}

      {sheet}

      <AlertDialog open={ask !== null} onOpenChange={(o) => { if (!o && !busy) { setAsk(null); setRefusal(null); } }}>
        <AlertDialogContent className="sm:max-w-[560px]" data-revoke-device={ask ? ask.id : undefined}>
          <AlertDialogHeader>
            <AlertDialogTitle>{revokeTitle(ask ? deviceName(ask) : "")}</AlertDialogTitle>
            <AlertDialogDescription asChild>
              <span className="flex flex-wrap items-center gap-1 text-dense text-muted-foreground">
                {asked && revokeWords(asked).body}
                <HelpTip label={REVOKE_DEVICE} text={REVOKE_HELP} />
              </span>
            </AlertDialogDescription>
            {unconfirmed && <p className="m-0 text-dense leading-relaxed text-foreground" data-last-phone>{unconfirmed}</p>}
          </AlertDialogHeader>
          {refusal && <RefusedError subject={REVOKE_DEVICE} message={refusal} />}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={busy}>{CANCEL}</AlertDialogCancel>
            <AlertDialogAction
              className={DANGER_FILL}
              aria-busy={busy || undefined}
              onClick={(e) => { e.preventDefault(); if (asked && !busy) void revoke(asked); }}
            >
              {busy && <Loader2Icon className="animate-spin" />} {REVOKE_DEVICE}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

// KeyFacts is the part of a device the Key cell reads.
export type KeyFacts = Pick<ApproverDeviceRow, "platform" | "key_security_level" | "attestation">;

// KeyCell says two facts in the words of the column's help icon. A plain
// chip says where the device says its signing key lives. On a phone a
// second amber chip says whether the phone sent an attestation, which
// Straza does not check. A browser has no second chip, and its software
// key is normal.
export function KeyCell({ device }: { device: KeyFacts }) {
  const key = isHardware(device) ? HARDWARE_KEY : SOFTWARE_KEY;
  if (!isPhone(device)) {
    return (
      <span className="flex flex-col items-start gap-0.5 whitespace-normal">
        <Chip tone="plain" data-key={key}>{key}</Chip>
        {key === SOFTWARE_KEY && <span className={SMALL}>{SOFTWARE_BROWSER}</span>}
      </span>
    );
  }
  return (
    <span className="flex flex-wrap items-start gap-1">
      <Chip tone="plain" data-key={key}>{key}</Chip>
      {isAttested(device)
        ? <Chip tone="warn" className="whitespace-normal" data-attested="unchecked">{ATTESTATION_UNCHECKED}</Chip>
        : <Chip tone="warn" className="whitespace-normal" data-attested="no">{NOT_ATTESTED}</Chip>}
    </span>
  );
}

// Stamp is a time the operator way: the relative reading, the absolute
// stamp with its zone on hover.
export function Stamp({ iso }: { iso: string }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="cursor-default tabular-nums text-text-2">{agoWord(iso)}</span>
      </TooltipTrigger>
      <TooltipContent>{absTime(iso)}</TooltipContent>
    </Tooltip>
  );
}
