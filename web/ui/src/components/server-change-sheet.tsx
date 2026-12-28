import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { Chip, type Tone } from "@/components/chip";
import { CloseAsk } from "@/components/close-ask";
import { HelpTip } from "@/components/help-tip";
import { PATH_WRAP, PathText } from "@/components/path-text";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { CAPS, ERROR, HINT } from "@/components/wizard/parts";
import { ManifestFold } from "@/components/yaml-fold";
import { type Dry, useDryRun } from "@/components/wizard/use-dry-run";
import { SaveNoteLine, useDraftSave, useWorkingDraft } from "@/components/use-draft-save";
import { type ApiError, type AppRow, type ManifestDoc, type ProviderRow, type SecretRow, listApps, listProviders, listSecrets } from "@/lib/api";
import {
  DRY_CHIP, DRY_UNREACHABLE, NOTHING_TO_SAVE, NOTHING_YET, NO_MANIFEST, READ_UNREACHABLE, SHEET_SUB, SHEET_TITLE, TOOL_CHANGED, gone, pausedWords, readRefused, reading, whenWords,
} from "@/lib/change-words";
import { toYAML } from "@/lib/manifest";
import { type ChangeRow, type Connection, type CredentialEdit, type Settings, changeRows, editBaseUrl, editConnection, editCredential, editSettings, narrowed, readConnection, readCredential, readSettings } from "@/lib/manifest-edit";
import { version } from "@/lib/public";
import { type HeaderRow, type RestRows, type RestToolDoc, credentialHeader, editHeaders, editRestTools, headerRows, restHeaders, storedRows, tickedTools } from "@/lib/rest-model";
import { SAVE_DRAFT, SAVE_PUBLISH, workingHolds } from "@/lib/save-words";
import { defaultRate } from "@/lib/server-words";
import { cn } from "@/lib/utils";
import { ConnectionFields, connectionMisses } from "./server-change-connection";
import { CredentialFields, credentialMisses } from "./server-change-credential";
import { RestAddressFields, RestToolsFields, restAddressMisses, restToolsMisses } from "./server-change-rest";
import { SettingsFields, settingsMisses } from "./server-change-settings";

// ChangeWhich names the Overview card a Change sheet edits, or the tools
// of a REST API server, whose Connection sheet edits its base address and
// its fixed headers.
export type ChangeWhich = "connection" | "credential" | "settings" | "tools";

// ChangeSheetProps is what the server page hands a Change sheet: the
// server as listed, which card is open (null when none), the server's
// current tool names for the exposure picker, the server-wide per-call
// timeout and the remote rate limit default from the config when it
// answered, the close callback, and the callback after a publish landed.
export type ChangeSheetProps = {
  app: AppRow;
  which: ChangeWhich | null;
  tools: string[];
  upstreamTimeout: number | null;
  remoteRps: number | null;
  // fill is typed into the Credential card's fields as the sheet opens.
  fill?: Partial<CredentialEdit>;
  onClose: () => void;
  onSaved: () => void;
};

// ChangeSheet is the sheet a Change button on a server's Overview opens:
// only that card's fields, prefilled from the installed manifest, what
// changes as you type, the server's own check, what publishing does, and
// the app.yaml it sends. Save draft adds the edited manifest to the
// person's working draft, and Save and publish publishes it under the same
// name. A publish that lands calls onSaved, then
// onClose. The sheet does not close while a save is in flight, and Escape,
// a click beside it, its close button and Cancel ask before they drop a
// change that no draft holds.
export function ChangeSheet(props: ChangeSheetProps) {
  const { which, onClose } = props;
  const [busy, setBusy] = React.useState(false);
  const [unsaved, setUnsaved] = React.useState(false);
  const [asking, setAsking] = React.useState(false);
  const leave = () => { if (busy) return; if (unsaved) setAsking(true); else onClose(); };
  return (
    <Sheet open={!!which} onOpenChange={(open) => { if (!open) leave(); }}>
      <SheetContent className={cn("w-full gap-0 p-0", which === "tools" ? "sm:max-w-[920px]" : "sm:max-w-[560px]")} data-change-sheet={which || undefined}>
        {which && <ChangeBody key={which} {...props} which={which} busy={busy} setBusy={setBusy} setUnsaved={setUnsaved} onLeave={leave} />}
        <CloseAsk open={asking} onOpenChange={setAsking} onDrop={onClose} />
      </SheetContent>
    </Sheet>
  );
}

type BodyProps = ChangeSheetProps & Foot & { which: ChangeWhich };

// Foot is what the sheet and its form share: whether a save is in flight,
// whether the form holds a change that no draft holds, and onLeave, which
// asks before it drops one.
type Foot = { busy: boolean; setBusy: (busy: boolean) => void; setUnsaved: (unsaved: boolean) => void; onLeave: () => void };

// Read is the installed manifest as this sheet got it from the server:
// still being read, read with the tool list to pick from and the
// fingerprint of what was read, read but the row carries no manifest, the
// row gone, or not read at all.
type Read =
  | { state: "loading" }
  | { state: "ready"; base: ManifestDoc; fingerprint: string; tools: string[]; short: boolean }
  | { state: "bare" }
  | { state: "gone" }
  | { state: "failed"; text: string };

// ChangeBody reads the server's own row as the sheet opens and edits that
// manifest, never the copy the page holds: a page whose reload after an
// earlier save is still in flight or failed would otherwise hand this
// sheet a stale manifest, and saving it would undo that save.
function ChangeBody({ app, which, tools, upstreamTimeout, remoteRps, fill, onClose, onSaved, onLeave, ...foot }: BodyProps) {
  const [toolsAt] = React.useState(tools);
  const [read, setRead] = React.useState<Read>({ state: "loading" });

  React.useEffect(() => {
    let alive = true;
    listApps().then(
      (rows) => {
        if (!alive) return;
        const fresh = (rows || []).find((r) => r.id === app.id);
        if (!fresh) { setRead({ state: "gone" }); return; }
        if (!fresh.manifest) { setRead({ state: "bare" }); return; }
        // The server lists what it offers only while an instance runs, so
        // without that list the picker falls back to the names the page
        // knows and says why it may be short.
        const offered = Array.isArray(fresh.offered) ? fresh.offered : null;
        setRead({ state: "ready", base: fresh.manifest, fingerprint: fresh.fingerprint || "", tools: offered || (toolsAt.length ? toolsAt : fresh.tools || []), short: !offered });
      },
      (e) => {
        const err = e as ApiError;
        if (alive) setRead({ state: "failed", text: err.unreachable ? READ_UNREACHABLE : readRefused(err.message) });
      },
    );
    return () => { alive = false; };
  }, [app.id, toolsAt]);

  const head = (
    <SheetHeader className="border-b border-border pr-12">
      <SheetTitle className="text-section leading-snug">{SHEET_TITLE[which]}<code className="font-mono">{app.name}</code></SheetTitle>
      {SHEET_SUB[which] && <SheetDescription>{SHEET_SUB[which]}</SheetDescription>}
    </SheetHeader>
  );

  if (read.state === "ready") {
    return (
      <>
        {head}
        <ChangeForm app={app} which={which} base={read.base} fingerprint={read.fingerprint} tools={read.tools} short={read.short}
          upstreamTimeout={upstreamTimeout} remoteRps={remoteRps} fill={fill} onClose={onClose} onSaved={onSaved} onLeave={onLeave} {...foot} />
      </>
    );
  }
  const say = read.state === "loading" ? reading(app.name) : read.state === "bare" ? NO_MANIFEST : read.state === "gone" ? gone(app.name) : read.text;
  return (
    <>
      {head}
      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 py-4" data-change-body>
        <p role="status" className={cn(HINT, "max-w-[75ch]")} data-change-say={read.state}>{say}</p>
      </div>
      <SheetFooter className="mt-0 border-t border-border">
        <div className="flex items-center justify-end gap-2">
          <Button variant="outline" onClick={onClose}>{read.state === "loading" ? "Cancel" : "Close"}</Button>
          {read.state === "loading" && (
            <Button aria-disabled="true" title={reading(app.name)} className="aria-disabled:cursor-not-allowed aria-disabled:opacity-50" data-change-save>
              {SAVE_PUBLISH}
            </Button>
          )}
        </div>
      </SheetFooter>
    </>
  );
}

type FormProps = Foot & {
  app: AppRow;
  which: ChangeWhich;
  base: ManifestDoc;
  // fingerprint names the manifest base was read from, "" when unknown.
  fingerprint: string;
  tools: string[];
  short: boolean;
  upstreamTimeout: number | null;
  remoteRps: number | null;
  fill?: Partial<CredentialEdit>;
  onClose: () => void;
  onSaved: () => void;
};

function ChangeForm({ app, which, base, fingerprint, tools, short, upstreamTimeout, remoteRps, fill, onClose, onSaved, busy, setBusy, setUnsaved, onLeave }: FormProps) {
  const [doc] = React.useState<ManifestDoc>(() => JSON.parse(JSON.stringify(base)) as ManifestDoc);
  const [conn, setConn] = React.useState(() => readConnection(doc));
  const [cred, setCred] = React.useState(() => ({ ...readCredential(doc), ...fill }));
  const [sets, setSets] = React.useState(() => readSettings(doc, tools));
  // A REST API server's Connection sheet changes only its base address and
  // its fixed headers, and its tools sheet the tools of its rest block.
  // strazad answers each stored tool with its name, access, description and
  // request.
  const storedTools = (doc.straza?.runtime?.rest?.tools || []) as RestToolDoc[];
  const [restRows, setRestRows] = React.useState(() => storedRows(storedTools));
  const [baseUrl, setBaseUrl] = React.useState(() => doc.straza?.runtime?.rest?.baseUrl || "");
  const [headers, setHeaders] = React.useState(() => headerRows(doc.straza?.runtime?.rest?.headers));
  const [tries, setTries] = React.useState(0);
  const [runtimes, setRuntimes] = React.useState<string[] | null>(null);
  const [providers, setProviders] = React.useState<ProviderRow[] | null | undefined>(undefined);
  // secrets are the server's stored secrets, read live as the Credential
  // sheet opens, null until they are read or when they cannot be.
  const [secrets, setSecrets] = React.useState<SecretRow[] | null>(null);
  const [asked, setAsked] = React.useState(false);
  const refusal = React.useRef<HTMLParagraphElement>(null);
  const body = React.useRef<HTMLDivElement>(null);

  React.useEffect(() => {
    let alive = true;
    if (which === "connection") version().then((v) => { if (alive) setRuntimes(v && Array.isArray(v.runtimes) ? v.runtimes : null); }, () => undefined);
    if (which === "credential") listProviders().then((p) => { if (alive) setProviders(Array.isArray(p) ? p : null); }, () => { if (alive) setProviders(null); });
    if (which === "credential") listSecrets(app.id).then((rows) => { if (alive) setSecrets(Array.isArray(rows) ? rows : []); }, () => undefined);
    return () => { alive = false; };
  }, [which, app.id]);

  // The fields arrive after the manifest is read, so the first text field
  // takes the focus here: a person who opened Connection to fix an address
  // starts typing in it. The sheet reclaims the focus it lost when the
  // waiting footer went away, so this waits for that to happen first.
  React.useEffect(() => {
    const t = setTimeout(() => body.current?.querySelector<HTMLElement>("input:not([type=checkbox]), textarea")?.focus(), 0);
    return () => clearTimeout(t);
  }, []);

  const kind = doc.straza?.runtime?.kind || "remote";
  const restAddress = which === "connection" && kind === "rest";
  const after = which === "tools" ? editRestTools(doc, tickedTools(restRows.tools, restRows.selection))
    : restAddress ? editHeaders(editBaseUrl(doc, baseUrl), restHeaders(headers))
      : which === "connection" ? editConnection(doc, conn) : which === "credential" ? editCredential(doc, cred) : editSettings(doc, sets, tools);
  const remote = defaultRate(kind);
  const misses = which === "tools" ? restToolsMisses(restRows, app.name)
    : restAddress ? restAddressMisses(baseUrl, headers, credentialHeader(doc))
      : which === "connection" ? connectionMisses(doc, conn) : which === "credential" ? credentialMisses(cred, kind) : settingsMisses(sets, tools, upstreamTimeout, remote, remoteRps);
  const rows = changeRows(doc, after, upstreamTimeout, remoteRps);
  const yaml = toYAML(after);
  const dry = useDryRun(yaml, rows.length > 0 && misses.length === 0 ? "live" : "off");
  const paused = !!app.paused;
  const paras = whenWords({ name: app.name, paused, which, before: doc, after, changed: rows.length > 0, secrets });
  const held = useWorkingDraft("App/" + app.name);
  const save = useDraftSave({ name: app.name, toast: paused ? pausedWords(app.name, after.straza?.runtime?.kind || "remote") : undefined, onPublished: () => { onSaved(); onClose(); } });
  React.useEffect(() => { setBusy(save.busy !== null); }, [save.busy, setBusy]);
  // A field that no save takes as it is written counts as a change too,
  // because closing would lose its text.
  const [unmet] = React.useState(misses.length);
  const changed = rows.length > 0 || misses.length > unmet;
  // An edit after a save that left the change in a draft drops the note
  // that names the draft, so closing asks again.
  React.useEffect(() => { save.edited(); }, [yaml, misses.length]); // eslint-disable-line react-hooks/exhaustive-deps
  const unsaved = changed && !save.note?.draft;
  React.useEffect(() => { setUnsaved(unsaved); return () => setUnsaved(false); }, [unsaved, setUnsaved]);

  const patchConn = (p: Partial<Connection>) => { setAsked(false); setConn((c) => ({ ...c, ...p })); };
  const patchCred = (p: Partial<CredentialEdit>) => { setAsked(false); setCred((c) => ({ ...c, ...p })); };
  const patchSets = (p: Partial<Settings>) => { setAsked(false); setSets((s) => ({ ...s, ...p })); };
  const patchRest = React.useCallback((update: (rows: RestRows) => RestRows) => { setAsked(false); setRestRows(update); }, []);
  const patchBase = (url: string) => { setAsked(false); setBaseUrl(url); };
  const patchHeaders = (rows: HeaderRow[]) => { setAsked(false); setHeaders(rows); };

  // send keeps both buttons clickable, and a click
  // that cannot save says why at the spot that needs the fix. Both send the
  // one App put, built from the manifest the sheet read live, with that
  // manifest's fingerprint, so strazad refuses a save that would undo what
  // someone else published while the sheet was open.
  const send = (publish: boolean) => {
    if (busy) return;
    if (misses.length) { setTries((n) => n + 1); document.getElementById(misses[0].id)?.focus(); return; }
    if (rows.length === 0) { setAsked(true); return; }
    if (dry.state === "refused") { refusal.current?.scrollIntoView({ block: "center" }); return; }
    const items = [{ kind: "App" as const, name: app.name, op: "put" as const, doc: yaml, expected_base: fingerprint }];
    void (publish ? save.saveAndPublish(items) : save.saveDraft(items));
  };

  let fields: React.ReactNode = null;
  if (which === "tools") fields = <RestToolsFields name={app.name} stored={storedTools} headers={doc.straza?.runtime?.rest?.headers} rows={restRows} setRows={patchRest} misses={misses} tries={tries} />;
  else if (restAddress) fields = <RestAddressFields url={baseUrl} set={patchBase} headers={headers} setHeaders={patchHeaders} credential={credentialHeader(doc)} misses={misses} tries={tries} />;
  else if (which === "connection") fields = <ConnectionFields name={app.name} base={doc} c={conn} set={patchConn} misses={misses} runtimes={runtimes} />;
  else if (which === "credential") fields = <CredentialFields base={doc} c={cred} set={patchCred} misses={misses} providers={providers} />;
  else fields = <SettingsFields name={app.name} s={sets} set={patchSets} misses={misses} tools={tools} short={short} upstreamTimeout={upstreamTimeout} remote={remote} remoteRps={remoteRps} exposure={kind !== "rest" || narrowed(doc)} />;

  return (
    <>
      <div ref={body} className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 py-4" data-change-body>
        {fields}
        <section className="flex flex-col gap-1.5">
          <div className="flex items-center gap-2">
            <span className={CAPS}>What changes</span>
            {!(dry.state === "ok" && save.note?.tone === "refused") && <DryChip dry={dry} />}
          </div>
          <Changes rows={rows} />
          <DryLine dry={dry} refusal={refusal} boxed={restAddress} />
        </section>
        {paras.length > 0 && (
          <section className="flex flex-col gap-1.5">
            <span className={CAPS}>When you publish</span>
            <div className="flex max-w-[75ch] flex-col gap-1.5 text-dense leading-relaxed text-text-2" data-when-save>
              {paras.map((p) => <p key={p} className="m-0">{p}</p>)}
            </div>
          </section>
        )}
        <ManifestFold yaml={yaml} />
      </div>
      <SheetFooter className="mt-0 border-t border-border">
        {save.note && <SaveNoteLine note={save.note} />}
        {held && <p className={cn(HINT, "m-0 max-w-[75ch]")} data-working-holds>{workingHolds(held, app.name)}</p>}
        {asked && rows.length === 0 && <p role="status" className={cn(ERROR, "m-0 text-right")} data-nothing-to-save>{NOTHING_TO_SAVE}</p>}
        <div className="flex items-center justify-end gap-2">
          <Button variant="outline" onClick={onLeave} disabled={busy}>Cancel</Button>
          <Button variant="outline" onClick={() => send(false)} disabled={busy} data-change-draft>
            {save.busy === "draft" && <Loader2Icon className="animate-spin" />}
            {SAVE_DRAFT}
          </Button>
          <Button onClick={() => send(true)} disabled={busy} data-change-save>
            {save.busy === "publish" && <Loader2Icon className="animate-spin" />}
            {SAVE_PUBLISH}
          </Button>
        </div>
      </SheetFooter>
      {save.dialog}
    </>
  );
}

// Changes is "What changes": each changed field, now and after publishing,
// and a tool that keeps its name and changes otherwise marked beside it.
function Changes({ rows }: { rows: ChangeRow[] }) {
  if (rows.length === 0) return <p className="m-0 rounded-md border border-dashed border-border px-3 py-2 text-caption text-muted-foreground" data-change-rows>{NOTHING_YET}</p>;
  const cell = "px-3 py-1.5 align-top break-words";
  return (
    <div className="overflow-x-auto rounded-md border border-border" data-change-rows>
      {/* On a phone the sheet is narrower than the floor, and the table scrolls in its box rather than breaking every word of the field column. */}
      <table className="w-full min-w-[480px] table-fixed text-dense">
        <colgroup><col className="w-[28%]" /><col className="w-[36%]" /><col className="w-[36%]" /></colgroup>
        <thead>
          <tr className="border-b border-border text-left text-caption text-muted-foreground">
            <th className={cn(cell, "font-medium")}><span className="sr-only">Field</span></th>
            <th className={cn(cell, "font-medium")}>Now</th>
            <th className={cn(cell, "font-medium")}>After publishing</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => (
            // Two tools of a REST API server can share a request, so a row is keyed by its place.
            <tr key={i} className="border-b border-border last:border-0">
              <td className={cn(cell, "text-foreground", PATH_WRAP)}><PathText>{r[0]}</PathText></td>
              <td className={cn(cell, "text-muted-foreground")}>{r[1]}</td>
              <td className={cn(cell, "text-foreground")}>
                {r[3] ? <span className="flex flex-wrap items-center gap-1.5">{r[2]}{" "}<Chip tone="accent">{TOOL_CHANGED}</Chip></span> : r[2]}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// DRY_TONE is the tone of the chip of each state of the check.
const DRY_TONE: Record<keyof typeof DRY_CHIP, Tone> = { pending: "plain", ok: "ok", refused: "danger", unreachable: "warn" };

// DryChip is the state of the server's own check of the edited manifest,
// as you type, beside "What changes": checking, accepted, refused, or not
// checked with why behind its help. It is nothing before the check runs,
// and the form shows no accepted beside the note of a save that strazad
// refused.
function DryChip({ dry }: { dry: Dry }) {
  if (dry.state === "idle") return null;
  return (
    <span role="status" className="flex items-center gap-1.5" data-dry-chip={dry.state}>
      <Chip tone={DRY_TONE[dry.state]}>{DRY_CHIP[dry.state]}</Chip>
      {dry.state === "unreachable" && <HelpTip label={DRY_CHIP.unreachable} text={DRY_UNREACHABLE} />}
    </span>
  );
}

// DryLine is the server's sentence under "What changes" when its check
// refuses the edited manifest. boxed draws it in a refused box, whose chip
// is the one beside "What changes".
function DryLine({ dry, refusal, boxed }: { dry: Dry; refusal: React.Ref<HTMLParagraphElement>; boxed: boolean }) {
  if (dry.state !== "refused") return null;
  if (boxed) {
    return (
      <p ref={refusal} role="status" className="m-0 flex flex-wrap items-center gap-2 rounded-md border border-danger/40 bg-danger-bg px-3 py-2.5 text-dense text-foreground" data-dry-run="refused">
        <span className="min-w-0 [overflow-wrap:anywhere]">{dry.text}</span>
      </p>
    );
  }
  return <p ref={refusal} role="status" className={cn(ERROR, "m-0")} data-dry-run="refused">{dry.text}</p>;
}
