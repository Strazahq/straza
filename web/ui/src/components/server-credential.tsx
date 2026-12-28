import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button, DANGER_FILL } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Chip, Pill, Tag } from "@/components/chip";
import { ForeignKeyBlock } from "@/components/draft-signin";
import { HelpTip } from "@/components/help-tip";
import { KIND_ICON } from "@/components/kind-icon";
import type { Fact } from "@/components/server-overview";
import { useListingFact } from "@/components/server-listing";
import { type ApiError, type AppRow, type Credential, type SecretRow, listSecrets, removeSecret, setSecret } from "@/lib/api";
import { type ForeignKey, foreignKey, signInFrom } from "@/lib/draft-values";
import { sentKey } from "@/lib/manifest-edit";
import { notify } from "@/lib/notify";
import { SERVICE_TOKEN, secretWords, signsItself, tokenFacts } from "@/lib/rest-wizard-words";
import { runtimeOf } from "@/lib/runtime-words";
import { storedNotLoaded } from "@/lib/say";
import { KIND_NAME, sentWords } from "@/lib/server-words";
import { mayChange } from "@/lib/session";
import { CREDENTIAL_CHOICES, ENV_WARNING_SHORT, SECRET_HINT, STORED_ENCRYPTED, absTime, agentsLine, kindLine, sendsWhat } from "@/lib/words";

const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";

type SecretsState = { kind: "loading" } | { kind: "ready"; rows: SecretRow[] } | { kind: "error"; err: ApiError };

// rowWord names the server's own row in the toasts and the Remove dialogs:
// what the way of a server's own token takes, else the shared secret.
const rowWord = (cred: Credential | undefined) => (cred?.kind === "service_token" ? secretWords(cred).label.toLowerCase() : "shared secret");
const NO_ROLE = "Pick the application role this secret is for.";
const UNUSED = "This credential type does not read it. Remove it or let agents fall back to it.";
// ONE_PROCESS_ROLES is what the help of Per-role secrets says on a command
// or a container server, which is one process and runs every call on the
// secret it started with.
const ONE_PROCESS_ROLES = "This server is one process. It runs every call on its own secret, and on the first role's by name when it has none.";
const UNUSED_REMOVE ="Nothing reads it while this credential type is set. Removing it changes no call. The stored value is deleted.";
// otherKind is the help of the shared row saved for another credential
// type than the server reads, and otherKindRole that of a role's row. Such
// a row is picked and refuses the calls that would run on it.
const otherKind = (caller: boolean) => "Saved for another credential type. " + (caller ? "Agents that fall back to it are" : "Calls are") + " refused until it is stored again.";
const otherKindRole = (caller: boolean, role: string) => "Saved for another credential type. " + (caller ? "Agents in " : "Calls by ") + role + " are refused until it is stored again or removed.";
// NO_ACCESS_REMOVE is the Remove line of a role's row that no call reads,
// because the role gives no access to this server or the server signs its
// own tokens, and noAccessHelp the help of a row of a role without access.
const NO_ACCESS_REMOVE = "Nothing reads it. Removing it changes no call. The stored value is deleted.";
const noAccessHelp = (role: string) => role + " gives no access to this server. Remove its secret.";
// The Remove lines of a command or a container server, whose one process
// starts on another secret, or on none, when the one it runs on goes.
const PROCESS_STOPS = "The server stops until a secret is set again.";
const processStartsOn = (role: string) => "The server starts again on the secret of " + role + ", and every call runs on it.";
const SHARED_FIRST = "No call uses this secret while the shared one is stored.";
const processRunsOn = (role: string) => "No call uses this secret. The server runs on the secret of " + role + ".";

// The words of the stored secret's row: its label for agents, and the
// state chips and pills.
const AGENTS_SECRET_LABEL = "Secret for agents";
const STORED = "stored";
const NOT_STORED = "not stored";
const OTHER_TYPE = "other type";
const refusedWord = (caller: boolean) => (caller ? "agents refused" : "calls refused");
const NOT_USED = "not used";
const KEPT_PER_PERSON = "kept per person";
const NOTHING = "none";
// The words of the Per-role secrets table.
const ROLE_SECRETS = "Per-role secrets";
const ROLE_COLUMNS = ["Role", "Fingerprint", "State"];
const NO_ROWS = "None";
const NOT_USED_HERE = "not used here";
const NO_ACCESS = "no access";
// ONE_KEY stands beside the head on a server that signs its own tokens, in
// place of the door to add a role's secret, with ONE_KEY_HELP behind it.
const ONE_KEY = "one key for the whole server";
const ONE_KEY_HELP = "The server signs with one key, so a role cannot have a key of its own.";

// NOT_KNOWN is what a card says of a fact the manifest holds when the row
// carries no manifest.
export const NOT_KNOWN = "Not known here: the console cannot read a stored manifest for this server.";

// readsShared tells whether a credential reads the server's shared secret:
// kind static, the server's own token, which is got with it, or a
// caller kind whose agents fall back to it.
export function readsShared(cred: Credential | undefined): boolean {
  const kind = (cred && cred.kind) || "none";
  return kind === "static" || kind === "service_token" || ((kind === "token" || kind === "oauth") && cred?.agents === "shared");
}

// readsKind is the type a stored row must be saved for to be read:
// service_token for the server's own token, static where the secret itself
// is sent, and empty where the credential reads no stored row.
function readsKind(cred: Credential | undefined): string {
  if (!readsShared(cred)) return "";
  return cred?.kind === "service_token" ? "service_token" : "static";
}

// sentBody is the Sent as value. A header the wizard can set is the code
// of its Sends preview, so the card and the wizard say it alike; a sign-in
// sends the person's token as a token does. A server's own token is its
// bearer as code. A header written in another form and an environment
// variable keep their words, which the preview has no shape for.
function sentBody(cred: Credential | undefined): React.ReactNode {
  const kind = cred?.kind || "none";
  if (kind === "service_token") return <code className={CODE}>{sentWords(cred)}</code>;
  const key = sentKey(cred?.inject);
  if (key !== "bearer" && key !== "basic" && key !== "header") return sentWords(cred);
  return <code className={CODE}>{sendsWhat(key, kind === "oauth" ? "token" : kind, cred?.inject?.name || "", "")}</code>;
}

// kindMore is kindLine after its first sentence, which names the kind the
// Type row already shows by its short name.
function kindMore(cred: Credential | undefined): string {
  const line = kindLine(cred);
  const i = line.indexOf(". ");
  return i < 0 ? "" : line.slice(i + 2);
}

// UseAccount starts the change of the server's account to the one of a
// pasted key, and answers whether that change went live.
export type UseAccount = (foreign: ForeignKey) => Promise<boolean>;

type FormProps = {
  app: AppRow;
  perRole: boolean;
  // roles are the roles that reach this server, which the picker offers
  // for a role's row.
  roles?: string[];
  onUseAccount?: UseAccount;
  onDone: (role: string) => void;
  onCancel: () => void;
  onRefused: (err: ApiError) => void;
};

// SecretForm stores one sealed value: the server's shared row when perRole
// is false, a role's own row otherwise. The value never leaves the input
// except in the one POST. The primary stays clickable while a field is
// missing and says what is missing under it. A key file of another account
// than the server names is not sent: the form shows both accounts, and with
// onUseAccount it offers to change the server's, keeps the key meanwhile and
// stores it once that change is live.
function SecretForm({ app, perRole, roles, onUseAccount, onDone, onCancel, onRefused }: FormProps) {
  const [value, setValue] = React.useState("");
  const [role, setRole] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [missing, setMissing] = React.useState<"value" | "role" | null>(null);
  const input = React.useRef<HTMLInputElement>(null);
  const trigger = React.useRef<HTMLButtonElement>(null);

  const sign = signInFrom(app.name, app.manifest);
  const foreign = sign && value ? foreignKey(sign, {}, value) : null;

  const store = async () => {
    if (perRole && !role) { setMissing("role"); trigger.current?.focus(); return; }
    if (!value) { setMissing("value"); input.current?.focus(); return; }
    setMissing(null);
    if (!foreign) await send();
  };
  const useAccount = async () => {
    if (foreign && onUseAccount && (await onUseAccount(foreign))) await send();
  };
  const send = async () => {
    setBusy(true);
    try {
      await setSecret(app.id, value, perRole ? role : "");
      notify.ok(perRole ? "The secret for " + role + " on " + app.name + " is stored." : "The " + rowWord(app.manifest?.straza?.credential) + " for " + app.name + " is stored.");
      onDone(perRole ? role : "");
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      onRefused(err);
      if (storedNotLoaded(err)) onDone(perRole ? role : "");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mt-2 flex flex-col gap-1.5" data-secret-form>
      <div className="flex flex-wrap items-center gap-2">
        {perRole && (
          <div className="flex flex-col gap-1">
            <Select value={role} onValueChange={(v) => { setRole(v); if (missing === "role") setMissing(null); }}>
              <SelectTrigger ref={trigger} size="sm" className="min-w-56" aria-label="role for the secret" aria-invalid={missing === "role" || undefined}>
                <SelectValue placeholder="Pick an application role" />
              </SelectTrigger>
              <SelectContent>
                {(roles || []).map((r) => <SelectItem key={r} value={r}>{r}</SelectItem>)}
              </SelectContent>
            </Select>
          </div>
        )}
        <Input
          ref={input}
          type="password"
          autoComplete="off"
          spellCheck={false}
          aria-label={perRole && role ? "secret for " + role : "secret"}
          aria-invalid={missing === "value" || undefined}
          className="h-8 w-64 font-mono"
          value={value}
          onChange={(e) => { setValue(e.target.value); if (missing === "value") setMissing(null); }}
        />
        <Pill>{STORED_ENCRYPTED}</Pill>
        <HelpTip label={STORED_ENCRYPTED} text={SECRET_HINT} />
        <Button size="sm" onClick={() => void store()} disabled={busy || !!foreign}>
          {busy && <Loader2Icon className="animate-spin" />}
          Store it
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel} disabled={busy}>Cancel</Button>
      </div>
      {foreign && <div className="max-w-xl"><ForeignKeyBlock foreign={foreign} onUse={onUseAccount && !perRole ? () => void useAccount() : undefined} /></div>}
      {missing && <p className="text-caption text-danger" role="alert">{missing === "role" ? NO_ROLE : secretWords(app.manifest?.straza?.credential).empty}</p>}
    </div>
  );
}

// useCredentialFacts reads the server's stored secrets and returns the
// Credential card's rows, one fact each, with the doors to set or remove a
// sealed secret, the Per-role secrets table to render under them, and the
// remove confirm to render beside them. The doors stay on a server a file
// defines, since a secret never lives in the file. A session that may not
// change the server reads the facts without the doors. The listing credential
// row follows the server's own secret where the page's objects answer says
// the server takes one. onUseAccount is there for a session that may change
// the account a server's own token is got for.
export function useCredentialFacts(app: AppRow, onRefused: (err: ApiError) => void, onUseAccount?: UseAccount): { facts: Fact[]; roles: React.ReactNode; overlay: React.ReactNode } {
  const [secrets, setSecrets] = React.useState<SecretsState>({ kind: "loading" });
  const [nonce, setNonce] = React.useState(0);
  const [form, setForm] = React.useState<"app" | "role" | null>(null);
  const [ask, setAsk] = React.useState<SecretRow | null>(null);
  const [busy, setBusy] = React.useState(false);
  const listing = useListingFact(app);

  React.useEffect(() => {
    let alive = true;
    listSecrets(app.id).then(
      (rows) => { if (alive) setSecrets({ kind: "ready", rows: Array.isArray(rows) ? rows : [] }); },
      (e) => { if (alive && (e as ApiError).status !== 401) setSecrets({ kind: "error", err: e as ApiError }); },
    );
    return () => { alive = false; };
  }, [app.id, nonce]);

  const reload = () => setNonce((n) => n + 1);
  const cred = app.manifest?.straza?.credential;

  const remove = async (row: SecretRow) => {
    setBusy(true);
    try {
      await removeSecret(app.id, row.role || "");
      notify.ok(row.role ? "The secret for " + row.role + " on " + app.name + " was removed." : "The " + rowWord(cred) + " for " + app.name + " was removed.");
      reload();
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      onRefused(err);
      if (storedNotLoaded(err)) reload();
    } finally {
      setBusy(false);
      setAsk(null);
    }
  };

  // An older server sends no manifest, so the kind is not known here; the
  // stored rows are what strazad holds, and the doors stay open the way the
  // old page kept them.
  const manifestKnown = !!app.manifest;
  const kind = cred?.kind || "none";
  const caller = kind === "token" || kind === "oauth";
  const what = kind === "token" ? "token" : "sign-in";
  const oneProcess = runtimeOf(app) === "command" || runtimeOf(app) === "oci";
  const sharedRow = !manifestKnown || readsShared(cred);
  // oneKey says the server signs its own tokens, which reads its own row
  // and no role's.
  const oneKey = kind === "service_token" && signsItself(cred?.serviceToken?.grant);
  const rows = secrets.kind === "ready" ? secrets.rows : [];
  const own = rows.find((r) => r.scope === "app" || !r.role);
  const perRole = rows.filter((r) => r.role);
  // unread tells a row saved for another type than the credential reads. A
  // row that names no type is never unread.
  const reads = manifestKnown ? readsKind(cred) : "";
  const unread = (r: SecretRow) => !!reads && !!r.kind && r.kind !== reads;
  // otherRoles are the roles whose row was saved for the other type, which
  // refuses their calls.
  const otherRoles = perRole.filter(unread).map((r) => r.role);
  // reached are the roles that hold an access row on this server. noAccess
  // tells a role's row whose role is not one of them, a role that no
  // longer exists included. It holds only where a role's secret is read
  // for each call: a command or a container process can start on any row.
  const reached = app.reached_by || [];
  const noAccess = (r: SecretRow) => !oneProcess && !!r.role && !reached.includes(r.role);
  // rolesKeep is said on removing the shared secret only while every role's
  // row is one a call reads.
  const rolesKeep = oneKey || otherRoles.length > 0 ? "" : " Roles with their own secret keep working.";
  const doorsOpen = secrets.kind === "ready";
  const canChange = mayChange(app);
  // secretLabel is the wizard's word for what the shared row holds: the
  // secret agents fall back to on a caller kind, else the credential's own.
  const secretLabel = caller ? AGENTS_SECRET_LABEL : secretWords(cred).label;
  const fact = [...CREDENTIAL_CHOICES, SERVICE_TOKEN].find((c) => c.kind === kind)?.fact;

  const stored = (() => {
    if (secrets.kind === "loading") return <span className="text-muted-foreground">Reading the stored credential.</span>;
    if (secrets.kind === "error") return "The stored credential could not be read: " + (secrets.err.unreachable ? "Straza did not answer" : secrets.err.message) + ". Reload the page to try again.";
    if (own) {
      const refused = refusedWord(caller);
      const state = !sharedRow
        ? <><Pill>{NOT_USED}</Pill><HelpTip label={NOT_USED} text={UNUSED} /></>
        : unread(own)
          ? <><Chip tone="warn">{OTHER_TYPE}</Chip><Chip tone="danger">{refused}</Chip><HelpTip label={refused} text={otherKind(caller)} /></>
          : <Chip tone="ok">{STORED}</Chip>;
      return (
        <div className="flex flex-wrap items-center gap-1.5">
          {state}
          <Pill>{absTime(own.set_at)}</Pill>
          <code className={CODE}>{own.fingerprint + "…"}</code>
          {canChange && (
            <span className="-ml-3 flex basis-full">
              <Button size="sm" variant="ghost" className="h-7" onClick={() => setForm("app")}>Set it again</Button>
              <Button size="sm" variant="ghost" className="h-7" onClick={() => setAsk(own)}>Remove</Button>
            </span>
          )}
        </div>
      );
    }
    if (sharedRow) {
      return (
        <div className="flex flex-wrap items-center gap-1.5">
          <Chip tone="warn">{NOT_STORED}</Chip>
          {canChange && <Button size="sm" variant="ghost" className="h-7" onClick={() => setForm("app")}>Set one</Button>}
        </div>
      );
    }
    return <Pill>{caller ? KEPT_PER_PERSON : NOTHING}</Pill>;
  })();

  const facts: Fact[] = [];
  facts.push(manifestKnown
    ? { label: "Type", body: <span className="inline-flex flex-wrap items-center gap-1.5"><Tag icon={KIND_ICON.credential}>{KIND_NAME[kind] || kind}</Tag>{fact && <Pill>{fact}</Pill>}</span>, help: kindMore(cred) || undefined }
    : { label: "Type", body: NOT_KNOWN + " The rows below are what Straza holds." });
  if (kind === "service_token") {
    facts.push(...tokenFacts(cred?.serviceToken).map((t): Fact => {
      const codes = t.values.map((v) => <code key={v} className={CODE}>{v}</code>);
      return { label: t.label, body: t.pill ? <Pill>{t.values[0]}</Pill> : codes.length > 1 ? <span className="flex flex-col items-start gap-1">{codes}</span> : codes[0] };
    }));
  }
  if (kind === "oauth") {
    const scopes = cred?.oauth?.scopes || [];
    facts.push({ label: "Provider and scopes", body: <>{cred?.oauth?.provider || "the provider"}{scopes.length ? <>{", scopes "}<code className={CODE}>{scopes.join(" ")}</code></> : ", no scopes named"}</> });
  }
  if (manifestKnown && kind !== "none") facts.push({ label: "Sent as", body: sentBody(cred) });
  if (caller) facts.push({ label: "Agents with nothing of their own", body: agentsLine(cred) });
  facts.push({
    label: secretLabel,
    help: kind === "service_token" ? secretWords(cred).hint : undefined,
    body: <>{stored}{form === "app" && doorsOpen && <SecretForm app={app} perRole={false} onUseAccount={onUseAccount} onDone={() => { setForm(null); reload(); }} onCancel={() => setForm(null)} onRefused={onRefused} />}</>,
  });
  if (listing) facts.push(listing);
  if (kind !== "none" && cred?.inject?.as === "env") facts.push({ label: "Risk", body: ENV_WARNING_SHORT });

  // roleState is the State cell of a role's row, the first case that fits,
  // with the sentence of its mark behind a help icon. A command or a
  // container process runs every call on the secret it started with, so a
  // role's row of the other type refuses no call there and is not used.
  const roleState = (r: SecretRow): React.ReactNode => {
    if (oneKey) return <Pill>{NOT_USED}</Pill>;
    if (!sharedRow) return <span className="flex items-center gap-1.5"><Pill>{NOT_USED}</Pill><HelpTip label={NOT_USED} text={UNUSED} /></span>;
    if (noAccess(r)) return <span className="flex items-center gap-1.5"><Chip tone="warn">{NO_ACCESS}</Chip><HelpTip label={NO_ACCESS} text={noAccessHelp(r.role)} /></span>;
    if (oneProcess && unread(r)) return <Pill>{NOT_USED}</Pill>;
    if (unread(r)) return <span className="flex items-center gap-1.5"><Chip tone="warn">{OTHER_TYPE}</Chip><HelpTip label={OTHER_TYPE} text={otherKindRole(caller, r.role)} /></span>;
    return null;
  };
  // Every stored role row shows whatever the kind is, since a row the kind
  // does not read today applies again when agents fall back to the shared
  // secret. The door to add one stays where a role secret is read. Where
  // each person's own token or sign-in is the credential, or the server
  // signs its own tokens, and no role has a row, the head says so and no
  // table stands under it.
  const roleHelp = doorsOpen && sharedRow && !oneKey ? (oneProcess ? ONE_PROCESS_ROLES : "A role's own secret replaces the shared one for that role's " + (caller ? "agents" : "calls") + ".") : "";
  const notUsedHere = doorsOpen && perRole.length === 0 && !sharedRow;
  const roles = (sharedRow || perRole.length > 0 || caller) && (
    <div className="mt-4" data-role-secrets>
      <div className="flex min-h-7 items-center gap-1.5" data-role-head>
        <h3 className="text-caption font-semibold text-foreground">{ROLE_SECRETS}</h3>
        {roleHelp && <HelpTip label={ROLE_SECRETS} text={roleHelp} />}
        {notUsedHere && <><Pill>{NOT_USED_HERE}</Pill><HelpTip label={NOT_USED_HERE} text={"Each person's own " + what + " is the credential."} /></>}
        {oneKey && <><Pill>{ONE_KEY}</Pill><HelpTip label={ONE_KEY} text={ONE_KEY_HELP} /></>}
        {canChange && doorsOpen && sharedRow && !oneKey && reached.length > 0 && <Button size="sm" variant="ghost" className="ml-auto h-7" onClick={() => setForm("role")}>Add for a role</Button>}
      </div>
      {doorsOpen && !notUsedHere && !(oneKey && perRole.length === 0) && (
        <div className="mt-2 overflow-hidden rounded-md border border-border">
          {/* The fixed columns fit their head, the fingerprint, the widest
              State and Remove; Role takes the rest, so the table fits the
              card and cuts a long name instead of scrolling. */}
          <Table className="table-fixed">
            <colgroup><col /><col className="w-[76px]" /><col className="w-[130px]" /><col className="w-[78px]" /></colgroup>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                {ROLE_COLUMNS.map((c) => <TableHead key={c} className="h-9 text-caption">{c}</TableHead>)}
                <TableHead className="h-9" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {perRole.length === 0 && <TableRow className="hover:bg-transparent"><TableCell colSpan={4} className="text-muted-foreground">{NO_ROWS}</TableCell></TableRow>}
              {perRole.map((r) => (
                <TableRow key={r.id}>
                  <TableCell className="pr-1"><Tag icon={KIND_ICON["role-application"]} title={r.role} className="max-w-full [&>svg]:shrink-0"><span className="min-w-0 truncate">{r.role}</span></Tag></TableCell>
                  <TableCell title={absTime(r.set_at)}><code className={CODE}>{r.fingerprint + "…"}</code></TableCell>
                  <TableCell className="pr-1">{roleState(r)}</TableCell>
                  <TableCell className="px-1 text-right">{canChange && <Button size="sm" variant="ghost" className="h-7 px-2" onClick={() => setAsk(r)}>Remove</Button>}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {form === "role" && doorsOpen && sharedRow && !oneKey && <SecretForm app={app} perRole roles={reached} onDone={() => { setForm(null); reload(); }} onCancel={() => setForm(null)} onRefused={onRefused} />}
    </div>
  );

  // word names the server's own row in the sentences below.
  const word = rowWord(cred);
  // roleRemove says what removing a role's row does, the first case that
  // fits. A role's row saved for the other type is still the row its
  // role's calls pick, and they are refused on it, so its removal lets
  // them fall back as any role's row does.
  const roleRemove = (r: SecretRow): string => {
    if (!sharedRow) return UNUSED_REMOVE;
    if (oneKey || noAccess(r)) return NO_ACCESS_REMOVE;
    if (!manifestKnown) return "Calls by " + r.role + " fall back to the shared secret. With none stored they run without one.";
    const who = (caller ? "Agents in " : "Calls by ") + r.role;
    if (own && !unread(own)) return who + " fall back to the " + word + ".";
    if (own) return who + " are refused until the " + word + " is stored again. The stored one was saved for the other credential type.";
    return who + " are refused until a " + word + " is set.";
  };

  // processRemove is what removing the row r does on a command or a
  // container server, which runs on the shared secret when one is stored and
  // else on the first role's by name. That row stops the server when it was
  // saved for the other type, because Straza passes over none.
  const processRemove = (r: SecretRow): string => {
    const byName = [...perRole].sort((a, b) => (a.role < b.role ? -1 : 1));
    if (r.role && own) return SHARED_FIRST;
    if (r.role && byName[0].role !== r.role) return unread(byName[0]) ? NO_ACCESS_REMOVE : processRunsOn(byName[0].role);
    const next = byName.find((x) => x.role !== r.role);
    return next && !unread(next) ? processStartsOn(next.role) : PROCESS_STOPS;
  };

  // removeLine is the one line of the Remove dialog for the row r. A row
  // saved for the other type has the words of any server.
  const removeLine = (r: SecretRow): string => {
    if (oneProcess && kind === "static" && !unread(r)) return processRemove(r);
    if (r.role) return roleRemove(r);
    if (!sharedRow || unread(r)) return UNUSED_REMOVE;
    if (caller) return "Agents with no token or sign-in of their own are refused until a secret is set again." + rolesKeep;
    if (kind === "static") return "Calls are refused until a secret is set again." + rolesKeep;
    if (kind === "service_token") return "Calls are refused until a " + word + " is set again." + rolesKeep;
    return "Calls and health checks run with no credential, except roles with their own. A server that needs one is degraded until a secret is set again.";
  };

  const overlay = (
    <AlertDialog open={ask !== null} onOpenChange={(open) => { if (!open) setAsk(null); }}>
      <AlertDialogContent className="sm:max-w-[560px]">
        <AlertDialogHeader>
          <AlertDialogTitle>{ask?.role ? "Remove the secret for " + ask.role + "?" : "Remove the " + word + "?"}</AlertDialogTitle>
          <AlertDialogDescription>{ask && removeLine(ask)}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy}>Cancel</AlertDialogCancel>
          <AlertDialogAction className={DANGER_FILL} disabled={busy} onClick={() => { if (ask) void remove(ask); }}>{kind === "service_token" && !ask?.role ? "Remove " + word : "Remove secret"}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );

  return { facts, roles, overlay };
}
