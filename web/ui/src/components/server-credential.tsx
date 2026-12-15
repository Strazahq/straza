import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { Button, DANGER_FILL } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Chip, Pill, Tag } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import { KIND_ICON } from "@/components/kind-icon";
import type { Fact } from "@/components/server-overview";
import { useListingFact } from "@/components/server-listing";
import { type ApiError, type AppRow, type Credential, type SecretRow, listSecrets, removeSecret, setSecret } from "@/lib/api";
import { sentKey } from "@/lib/manifest-edit";
import { notify } from "@/lib/notify";
import { PROOF_SECRET, SERVICE_TOKEN } from "@/lib/rest-wizard-words";
import { runtimeOf } from "@/lib/runtime-words";
import { KIND_NAME, sentWords } from "@/lib/server-words";
import { CREDENTIAL_CHOICES, ENV_WARNING_SHORT, SECRET_HINT, STORED_ENCRYPTED, absTime, agentsLine, kindLine, sendsWhat } from "@/lib/words";

const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";

type SecretsState = { kind: "loading" } | { kind: "ready"; rows: SecretRow[] } | { kind: "error"; err: ApiError };

const EMPTY_VALUE = "Type the secret the server expects.";
// EMPTY_VALUE_TOKEN is EMPTY_VALUE on a server that gets its own token with
// a client secret, which goes to the token address. EMPTY_VALUE_KEY is the
// line for a private key, which signs the token request and is not sent.
const EMPTY_VALUE_TOKEN = "Type the client secret the token address expects.";
const EMPTY_VALUE_KEY = "Paste the private key this server signs its token request with.";

// emptyValue is the line the Set form shows when no value was typed.
function emptyValue(cred: Credential | undefined): string {
  if (cred?.kind !== "service_token") return EMPTY_VALUE;
  return cred.serviceToken?.grant === "assertion" ? EMPTY_VALUE_KEY : EMPTY_VALUE_TOKEN;
}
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
// NO_ACCESS_REMOVE is the Remove line of a role's row whose role gives no
// access to this server, and noAccessHelp the help of such a row.
const NO_ACCESS_REMOVE = "Nothing reads it. Removing it changes no call. The stored value is deleted.";
const noAccessHelp = (role: string) => role + " gives no access to this server. Remove its secret.";

// The words of the stored secret's row: its label where the wizard has no
// constant for it, and the state chips and pills.
const SECRET_LABEL = "Secret";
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

// NOT_KNOWN is what a card says of a fact the manifest holds when the row
// carries no manifest.
export const NOT_KNOWN = "Not known here: the console cannot read a stored manifest for this server.";

// readsShared tells whether a credential reads the server's shared secret:
// kind static, the server's own token, which is fetched with it, or a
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

type FormProps = {
  app: AppRow;
  perRole: boolean;
  // roles are the roles that reach this server, which the picker offers
  // for a role's row.
  roles?: string[];
  onDone: (role: string) => void;
  onCancel: () => void;
  onRefused: (err: ApiError) => void;
};

// SecretForm stores one sealed value: the server's shared row when perRole
// is false, a role's own row otherwise. The value never leaves the input
// except in the one POST. The primary stays clickable while a field is
// missing and says what is missing under it.
function SecretForm({ app, perRole, roles, onDone, onCancel, onRefused }: FormProps) {
  const [value, setValue] = React.useState("");
  const [role, setRole] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [missing, setMissing] = React.useState<"value" | "role" | null>(null);
  const input = React.useRef<HTMLInputElement>(null);
  const trigger = React.useRef<HTMLButtonElement>(null);

  const store = async () => {
    if (perRole && !role) { setMissing("role"); trigger.current?.focus(); return; }
    if (!value) { setMissing("value"); input.current?.focus(); return; }
    setMissing(null);
    setBusy(true);
    try {
      await setSecret(app.id, value, perRole ? role : "");
      notify.ok(perRole ? "The secret for " + role + " on " + app.name + " is stored." : "The shared secret for " + app.name + " is stored.");
      onDone(perRole ? role : "");
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      onRefused(err);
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
        <Button size="sm" onClick={() => void store()} disabled={busy}>
          {busy && <Loader2Icon className="animate-spin" />}
          Store it
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel} disabled={busy}>Cancel</Button>
      </div>
      {missing && <p className="text-caption text-danger" role="alert">{missing === "role" ? NO_ROLE : emptyValue(app.manifest?.straza?.credential)}</p>}
    </div>
  );
}

// useCredentialFacts reads the server's stored secrets and returns the
// Credential card's rows, one fact each, with the doors to set or remove a
// sealed secret, the Per-role secrets table to render under them, and the
// remove confirm to render beside them. The doors stay on a server a file
// defines, since a secret never lives in the file. The listing credential
// row follows the server's own secret where the page's objects answer says
// the server takes one.
export function useCredentialFacts(app: AppRow, onRefused: (err: ApiError) => void): { facts: Fact[]; roles: React.ReactNode; overlay: React.ReactNode } {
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

  const remove = async (row: SecretRow) => {
    setBusy(true);
    try {
      await removeSecret(app.id, row.role || "");
      notify.ok(row.role ? "The secret for " + row.role + " on " + app.name + " was removed." : "The shared secret for " + app.name + " was removed.");
      reload();
    } catch (e) {
      const err = e as ApiError;
      if (err.status === 401) return;
      onRefused(err);
    } finally {
      setBusy(false);
      setAsk(null);
    }
  };

  const cred = app.manifest?.straza?.credential;
  // An older server sends no manifest, so the kind is not known here; the
  // stored rows are what strazad holds, and the doors stay open the way the
  // old page kept them.
  const manifestKnown = !!app.manifest;
  const kind = cred?.kind || "none";
  const caller = kind === "token" || kind === "oauth";
  const what = kind === "token" ? "token" : "sign-in";
  const oneProcess = runtimeOf(app) === "command" || runtimeOf(app) === "oci";
  const sharedRow = !manifestKnown || readsShared(cred);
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
  const rolesKeep = otherRoles.length > 0 ? "" : " Roles with their own secret keep working.";
  const doorsOpen = secrets.kind === "ready";
  // secretLabel is the wizard's word for what the shared row holds: the
  // proof of a server's own token, the secret agents fall back to on a
  // caller kind, else the one shared secret.
  const secretLabel = kind === "service_token" ? PROOF_SECRET[cred?.serviceToken?.grant === "assertion" ? "assertion" : "secret"].label : caller ? AGENTS_SECRET_LABEL : SECRET_LABEL;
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
          <span className="-ml-3 flex basis-full">
            <Button size="sm" variant="ghost" className="h-7" onClick={() => setForm("app")}>Set it again</Button>
            <Button size="sm" variant="ghost" className="h-7" onClick={() => setAsk(own)}>Remove</Button>
          </span>
        </div>
      );
    }
    if (sharedRow) {
      return (
        <div className="flex flex-wrap items-center gap-1.5">
          <Chip tone="warn">{NOT_STORED}</Chip>
          <Button size="sm" variant="ghost" className="h-7" onClick={() => setForm("app")}>Set one</Button>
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
    const st = cred?.serviceToken;
    const scopes = st?.scopes || [];
    facts.push(
      { label: "Token address", body: <code className={CODE}>{st?.tokenUrl || ""}</code> },
      { label: "Proves itself with", body: <Pill>{st?.grant === "assertion" ? "a private key" : "a client secret"}</Pill> },
      { label: "Client id", body: <code className={CODE}>{st?.clientId || ""}</code> },
      { label: "Scopes", body: scopes.length ? <code className={CODE}>{scopes.join(" ")}</code> : <Pill>none</Pill> },
    );
  }
  if (kind === "oauth") {
    const scopes = cred?.oauth?.scopes || [];
    facts.push({ label: "Provider and scopes", body: <>{cred?.oauth?.provider || "the provider"}{scopes.length ? <>{", scopes "}<code className={CODE}>{scopes.join(" ")}</code></> : ", no scopes named"}</> });
  }
  if (manifestKnown && kind !== "none") facts.push({ label: "Sent as", body: sentBody(cred) });
  if (caller) facts.push({ label: "Agents with nothing of their own", body: agentsLine(cred) });
  facts.push({
    label: secretLabel,
    body: <>{stored}{form === "app" && doorsOpen && <SecretForm app={app} perRole={false} onDone={() => { setForm(null); reload(); }} onCancel={() => setForm(null)} onRefused={onRefused} />}</>,
  });
  if (listing) facts.push(listing);
  if (kind !== "none" && cred?.inject?.as === "env") facts.push({ label: "Risk", body: ENV_WARNING_SHORT });

  // roleState is the State cell of a role's row, the first case that fits,
  // with the sentence of its mark behind a help icon. A command or a
  // container process runs every call on the secret it started with, so a
  // role's row of the other type refuses no call there and is not used.
  const roleState = (r: SecretRow): React.ReactNode => {
    if (!sharedRow) return <span className="flex items-center gap-1.5"><Pill>{NOT_USED}</Pill><HelpTip label={NOT_USED} text={UNUSED} /></span>;
    if (noAccess(r)) return <span className="flex items-center gap-1.5"><Chip tone="warn">{NO_ACCESS}</Chip><HelpTip label={NO_ACCESS} text={noAccessHelp(r.role)} /></span>;
    if (oneProcess && unread(r)) return <Pill>{NOT_USED}</Pill>;
    if (unread(r)) return <span className="flex items-center gap-1.5"><Chip tone="warn">{OTHER_TYPE}</Chip><HelpTip label={OTHER_TYPE} text={otherKindRole(caller, r.role)} /></span>;
    return null;
  };
  // Every stored role row shows whatever the kind is, since a row the kind
  // does not read today applies again when agents fall back to the shared
  // secret. The door to add one stays where a role secret is read. Where
  // each person's own token or sign-in is the credential and no role has a
  // row, the head says so and no table stands under it.
  const roleHelp = doorsOpen && sharedRow ? (oneProcess ? ONE_PROCESS_ROLES : "A role's own secret replaces the shared one for that role's " + (caller ? "agents" : "calls") + ".") : "";
  const notUsedHere = doorsOpen && perRole.length === 0 && !sharedRow;
  const roles = (sharedRow || perRole.length > 0 || caller) && (
    <div className="mt-4" data-role-secrets>
      <div className="flex min-h-7 items-center gap-1.5" data-role-head>
        <h3 className="text-caption font-semibold text-foreground">{ROLE_SECRETS}</h3>
        {roleHelp && <HelpTip label={ROLE_SECRETS} text={roleHelp} />}
        {notUsedHere && <><Pill>{NOT_USED_HERE}</Pill><HelpTip label={NOT_USED_HERE} text={"Each person's own " + what + " is the credential."} /></>}
        {doorsOpen && sharedRow && reached.length > 0 && <Button size="sm" variant="ghost" className="ml-auto h-7" onClick={() => setForm("role")}>Add for a role</Button>}
      </div>
      {doorsOpen && !notUsedHere && (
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
                  <TableCell className="px-1 text-right"><Button size="sm" variant="ghost" className="h-7 px-2" onClick={() => setAsk(r)}>Remove</Button></TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {form === "role" && doorsOpen && sharedRow && <SecretForm app={app} perRole roles={reached} onDone={() => { setForm(null); reload(); }} onCancel={() => setForm(null)} onRefused={onRefused} />}
    </div>
  );

  // roleRemove says what removing a role's row does, the first case that
  // fits. A role's row saved for the other type is still the row its
  // role's calls pick, and they are refused on it, so its removal lets
  // them fall back as any role's row does.
  const roleRemove = (r: SecretRow): string => {
    if (!sharedRow) return UNUSED_REMOVE;
    if (noAccess(r)) return NO_ACCESS_REMOVE;
    if (!manifestKnown) return "Calls by " + r.role + " fall back to the shared secret. With none stored they run without one.";
    const who = (caller ? "Agents in " : "Calls by ") + r.role;
    if (own && !unread(own)) return who + " fall back to the shared secret.";
    if (own) return who + " are refused until the shared secret is stored again. The stored one was saved for the other credential type.";
    return who + " are refused until a shared secret is set.";
  };

  const overlay = (
    <AlertDialog open={ask !== null} onOpenChange={(open) => { if (!open) setAsk(null); }}>
      <AlertDialogContent className="sm:max-w-[560px]">
        <AlertDialogHeader>
          <AlertDialogTitle>{ask?.role ? "Remove the secret for " + ask.role + "?" : "Remove the shared secret?"}</AlertDialogTitle>
          <AlertDialogDescription>
            {ask?.role
              ? roleRemove(ask)
              : !sharedRow || (ask && unread(ask))
                ? UNUSED_REMOVE
                : caller
                  ? "Agents with no token or sign-in of their own are refused until a secret is set again." + rolesKeep
                  : kind === "static" || kind === "service_token"
                    ? "Calls are refused until a secret is set again." + rolesKeep
                    : "Calls and health checks run with no credential, except roles with their own. A server that needs one is degraded until a secret is set again."}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel disabled={busy}>Cancel</AlertDialogCancel>
          <AlertDialogAction className={DANGER_FILL} disabled={busy} onClick={() => { if (ask) void remove(ask); }}>Remove secret</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );

  return { facts, roles, overlay };
}
