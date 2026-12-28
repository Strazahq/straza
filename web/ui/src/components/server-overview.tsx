import * as React from "react";
import { Button } from "@/components/ui/button";
import { HelpTip } from "@/components/help-tip";
import type { ChangeWhich } from "@/components/server-change-sheet";
import { OriginLine } from "@/components/origin-line";
import { HeaderList } from "@/components/rest/fixed-headers";
import { NOT_KNOWN, type UseAccount, useCredentialFacts } from "@/components/server-credential";
import { Tag } from "@/components/chip";
import { KIND_ICON } from "@/components/kind-icon";
import { type ApiError, type AppRow, type Credential, listUsers, query } from "@/lib/api";
import { notify } from "@/lib/notify";
import { joinArgs, narrowed } from "@/lib/manifest-edit";
import {
  ABOVE_IT, ACCESS_CHECK, ADMIN_ROLE_HELP, ADMIN_ROLE_HINT, CARD, CHECKS_LABEL, HOLDERS_NEXT, HOLDERS_NOT_READ, HOLDERS_NOT_READABLE, NOBODY_HOLDS, OTHER_ADMIN_ROLES, POLICY_CHECK,
  exposeWords, rpsWords, timeoutWords, transportWords,
} from "@/lib/server-words";
import { CHANGE_ADDRESS, ONLY_GLOBAL_REST, addressAndToolsHeld, runtimeOf } from "@/lib/runtime-words";
import { type UserKind, userKind } from "@/lib/user-look";

// CODE is the mono chip for an identifier, a path or a command in a row.
export const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";
const DT = "pt-0.5 text-caption font-semibold uppercase tracking-[.06em] text-muted-foreground";
const DD = "m-0 min-w-0 text-dense leading-relaxed text-text-2 [overflow-wrap:anywhere]";

// Fact is one labeled row of a card: the label, the value, optional lines
// under the value, muted (sub) or in the warn hue (warn), and the sentence
// behind a help icon beside the label (help), which a ruled card draws.
export type Fact = { label: string; body: React.ReactNode; sub?: string; warn?: string; help?: string };

const RULED_DT = "flex min-h-7 flex-wrap items-center gap-1.5 text-caption font-semibold text-muted-foreground";
const RULED_DD = "m-0 flex min-h-7 min-w-0 items-center text-dense leading-relaxed text-text-2 [overflow-wrap:anywhere]";

// Facts renders labeled rows, the label column left and the value right.
// ruled draws them as a table with a rule under every row and a label
// column of 200 px, with the help icon beside a label, the way every card
// of a server's Overview draws them. A table that ends its card draws no
// rule under its last row, which would stand right above the card's border.
export function Facts({ facts, ruled }: { facts: Fact[]; ruled?: boolean }) {
  if (ruled) {
    return (
      <dl className="-mt-2 mb-0 [&:last-child>div:last-child]:border-b-0" data-ruled>
        {facts.map((f) => (
          <div key={f.label} className="grid grid-cols-1 items-start gap-y-1 border-b border-border py-2 sm:grid-cols-[200px_minmax(0,1fr)] sm:[&>dt]:pr-3">
            <dt className={RULED_DT}>{f.label}{f.help && <HelpTip label={f.label} text={f.help} />}</dt>
            <dd className={RULED_DD}>
              <div className="min-w-0 flex-1">
                {f.body}
                {f.sub && <span className="block text-caption text-muted-foreground" data-sub>{f.sub}</span>}
                {f.warn && <span className="block text-caption text-warn" data-warn>{f.warn}</span>}
              </div>
            </dd>
          </div>
        ))}
      </dl>
    );
  }
  return (
    <dl className="m-0 grid grid-cols-1 gap-x-5 gap-y-2.5 sm:grid-cols-[200px_minmax(0,1fr)]">
      {facts.map((f) => (
        <React.Fragment key={f.label}>
          <dt className={DT}>{f.label}</dt>
          <dd className={DD}>
            {f.body}
            {f.sub && <span className="block text-caption text-muted-foreground" data-sub>{f.sub}</span>}
            {f.warn && <span className="block text-caption text-warn" data-warn>{f.warn}</span>}
          </dd>
        </React.Fragment>
      ))}
    </dl>
  );
}

// Address is a remote server's address as a code chip with a Copy button;
// the toast says whether the clipboard took it.
export function Address({ url }: { url: string }) {
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(url);
      notify.ok("Copied the address.");
    } catch {
      notify.failed("The address could not be copied: the browser refused the clipboard. Select it and copy it by hand.");
    }
  };
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <code className={CODE}>{url}</code>
      <Button variant="outline" size="sm" aria-label="Copy the address" onClick={() => void copy()}>Copy</Button>
    </span>
  );
}

type EnvVar = { name?: string; value?: string };

// envBody lists a command's environment as name=value, then the variable
// the credential is sent in, whose value is the stored secret.
function envBody(env: unknown[] | undefined, cred: Credential | undefined): React.ReactNode {
  const vars = (env || []) as EnvVar[];
  const sealed = cred && cred.kind && cred.kind !== "none" && cred.inject?.as === "env" ? cred.inject.name || "" : "";
  if (vars.length === 0 && !sealed) return "None.";
  return (
    <span className="flex flex-col items-start gap-1">
      {vars.map((v, i) => <code key={i} className={CODE}>{(v.name || "") + "=" + (v.value || "")}</code>)}
      {sealed && <span><code className={CODE}>{sealed}</code>{" = the stored secret"}</span>}
    </span>
  );
}

// connectionFacts is how Straza reaches the server: the transport, what
// the runtime runs or where it answers, and its version.
function connectionFacts(app: AppRow): Fact[] {
  const rt = app.manifest?.straza?.runtime;
  const kind = rt?.kind || app.runtime;
  const facts: Fact[] = [{ label: "Transport", body: transportWords(kind) }];
  const url = rt?.remote?.url || app.url;
  if (kind === "remote" && url) facts.push({ label: "Address", body: <Address url={url} /> });
  const base = rt?.rest?.baseUrl || app.url;
  if (kind === "rest" && base) facts.push({ label: "Base address", body: <Address url={base} /> });
  if (kind === "rest") facts.push({ label: "Fixed headers", body: <HeaderList headers={rt?.rest?.headers} /> });
  const cmd = rt?.command;
  if (kind === "command" && cmd) {
    facts.push({ label: "Executable", body: <code className={CODE}>{cmd.exec || ""}</code> });
    facts.push({ label: "Arguments", body: cmd.args && cmd.args.length ? <code className={CODE}>{joinArgs(cmd.args)}</code> : "None." });
    facts.push({ label: "Working directory", body: cmd.workdir ? <code className={CODE}>{cmd.workdir}</code> : "Straza's own." });
    facts.push({ label: "Environment", body: envBody(cmd.env, app.manifest?.straza?.credential) });
  }
  if (kind === "oci" && rt?.oci?.image) facts.push({ label: "Image", body: <code className={CODE}>{rt.oci.image}</code> });
  // The wizard writes version 0 for a server with no registry record.
  facts.push({ label: "Version", body: app.version && app.version !== "0" ? app.version : "Not recorded." });
  if (kind === "remote" && rt?.remote?.auth === "passthrough") facts.push({ label: "Authentication", body: "Straza adds no credential: auth passthrough is set in its manifest." });
  return facts;
}

// settingsFacts is what Straza lets through: the description, the tools it
// exposes, the rate limit and the per-call timeout. A cpu or mem limit in
// the manifest is not shown, since no runtime applies it. A REST API
// server has an exposure fact only when its document narrows it.
function settingsFacts(app: AppRow, upstreamTimeout: number | null, remoteRps: number | null): Fact[] {
  if (!app.manifest) return [{ label: "Manifest", body: NOT_KNOWN }];
  const s = app.manifest.straza;
  const kind = s?.runtime?.kind || app.runtime;
  return [
    { label: "Description", body: app.manifest.metadata?.description || "None." },
    ...(kind === "rest" && !narrowed(app.manifest) ? [] : [{ label: "Tools exposed", body: exposeWords(s?.exposure?.tools) }]),
    { label: "Rate limit", body: rpsWords(s?.limits?.rps, kind, remoteRps) },
    { label: "Per-call timeout", body: timeoutWords(s?.limits?.timeoutSeconds, upstreamTimeout) },
  ];
}

// Holder is one holder of the admin role: the name and the kind its tag
// shows.
type Holder = { name: string; kind: UserKind };
type Holders = { kind: "reading" } | { kind: "ready"; names: Holder[] } | { kind: "closed" } | { kind: "failed" };

// useHolders reads who holds the server's admin role, one page of a
// hundred the way the role page's Holders tab reads it. A session that may
// not list users, a server admin among them, gets the closed word.
function useHolders(role: string | undefined): Holders {
  const [state, setState] = React.useState<Holders>({ kind: "reading" });
  React.useEffect(() => {
    let alive = true;
    if (!role) { setState({ kind: "failed" }); return; }
    setState({ kind: "reading" });
    listUsers(query({ role, sort: "name", order: "asc", limit: 100 })).then(
      (page) => { if (alive) setState({ kind: "ready", names: page.items.map((u) => ({ name: u.username, kind: userKind(u) })) }); },
      (e) => { if (alive) setState({ kind: (e as ApiError).status === 403 ? "closed" : "failed" }); },
    );
    return () => { alive = false; };
  }, [role]);
  return state;
}

// adminRoleFacts is who may change the server: the minted role as a tag
// with its kind's icon and its help, its holders as tags with their kind's
// icon, and the two roles above every server as tags.
function adminRoleFacts(app: AppRow, holders: Holders): Fact[] {
  const role = app.admin_role;
  const roleBody = role
    ? <span className="inline-flex flex-wrap items-center gap-1.5"><Tag icon={KIND_ICON["role-server-admin"]}>{role}</Tag><HelpTip label="admin role" text={ADMIN_ROLE_HELP} /></span>
    : NOT_KNOWN;
  const holdersBody = holders.kind === "ready"
    ? holders.names.length ? <span className="inline-flex flex-wrap gap-1">{holders.names.map((h) => <Tag key={h.name} icon={KIND_ICON[h.kind]} agent={h.kind === "agent"} data-holder={h.name}>{h.name}</Tag>)}</span> : NOBODY_HOLDS
    : holders.kind === "closed" ? HOLDERS_NOT_READABLE : holders.kind === "failed" ? HOLDERS_NOT_READ : "Reading.";
  return [
    { label: "Admin role", body: roleBody },
    { label: "Holders", body: holdersBody, sub: holders.kind === "ready" && holders.names.length ? HOLDERS_NEXT : undefined },
    { label: OTHER_ADMIN_ROLES, body: <span className="inline-flex flex-wrap gap-1">{ABOVE_IT.map((r) => <Tag key={r} icon={KIND_ICON["role-straza"]}>{r}</Tag>)}</span> },
  ];
}

// door is the Change button's own words where they name what it changes,
// and held the line that stands in its place for a person who may not.
type CardProps = { title: string; which: ChangeWhich | "admin-role"; onChange: ((which: ChangeWhich) => void) | null; door?: string; held?: string; children: React.ReactNode };

// Card is one Overview widget: its header with the title and the Change
// button when the console may change the server, then its rows.
function Card({ title, which, onChange, door, held, children }: CardProps) {
  const id = React.useId();
  return (
    <section aria-labelledby={id} className="rounded-md border border-border bg-card" data-card={which}>
      <header className="flex items-center gap-2 border-b border-border px-4 py-3">
        <div className="min-w-0"><h2 id={id} className="text-dense font-semibold text-foreground">{title}</h2></div>
        {onChange && which !== "admin-role" && (door
          ? <Button variant="outline" size="sm" className="ml-auto" onClick={() => onChange(which)}>{door}</Button>
          : <Button variant="outline" size="sm" className="ml-auto" aria-label={"Change " + title.toLowerCase()} onClick={() => onChange(which)}>Change</Button>)}
        {held && <span className="ml-auto max-w-[60%] text-right text-caption text-muted-foreground" data-held-door>{held}</span>}
      </header>
      <div className="px-4 py-3">{children}</div>
    </section>
  );
}

type Props = {
  app: AppRow;
  upstreamTimeout: number | null;
  remoteRps: number | null;
  // globalAdmin says the session may write the apps area, which a change of
  // a REST API server's address needs.
  globalAdmin: boolean;
  // onChange opens a card's Change sheet, null for a session that may not
  // change this server.
  onChange: ((which: ChangeWhich) => void) | null;
  onRefused: (err: ApiError) => void;
  // onUseAccount opens the Change sheet of Server authentication with the
  // account of a pasted key filled in, and answers whether it was published.
  onUseAccount?: UseAccount;
  onInspectAccess?: () => void;
  onTest?: () => void;
};

// ServerOverview is the Overview tab of a server's page: the origin line,
// then the Connection, Credential, Settings and Administered by cards.
// Every card with a stored manifest carries Change, a server a file names
// included, since the file proposes drafts and owns nothing. A row with no
// stored manifest has no Change, because a sheet
// would have nothing to edit. Administered by is read-only for everyone,
// because the role is set at the mint and goes with the server. On a REST
// API server, Connection carries Change address for a global admin and
// says who changes it to anyone else. Its Credential carries Change for
// its own admin too, since strazad refuses them no change of
// straza.credential between none and one shared secret.
export function ServerOverview({ app, upstreamTimeout, remoteRps, globalAdmin, onChange, onRefused, onUseAccount, onInspectAccess, onTest }: Props) {
  const credential = useCredentialFacts(app, onRefused, onChange && globalAdmin ? onUseAccount : undefined);
  const holders = useHolders(app.admin_role);
  const change = !app.manifest ? null : onChange;
  const kind = runtimeOf(app);
  const rest = kind === "rest";
  const shapeHeld = addressAndToolsHeld(kind, globalAdmin);
  return (
    <div className="server-overview" data-server-overview>
      <OriginLine object={"App/" + app.name} name={app.name} file={app.file} differs={app.file_differs} />
      <div className="server-overview-cards">
      <Card title={CARD.connection.title} which="connection" onChange={shapeHeld ? null : change} door={rest ? CHANGE_ADDRESS : undefined} held={change && shapeHeld ? ONLY_GLOBAL_REST : undefined}>
        <Facts facts={connectionFacts(app)} ruled />
      </Card>
      <Card title={CARD.credential.title} which="credential" onChange={change}>
        <Facts facts={credential.facts} ruled />
        {credential.roles}
        {credential.overlay}
      </Card>
      <section className="server-access-guide" aria-label={CHECKS_LABEL}>
        <div><h2>{ACCESS_CHECK.title}</h2>{onInspectAccess && <Button variant="outline" size="sm" onClick={onInspectAccess}>{ACCESS_CHECK.action}</Button>}</div>
        <div><h2>{POLICY_CHECK.title}</h2>{onTest && <Button variant="outline" size="sm" onClick={onTest}>{POLICY_CHECK.action}</Button>}</div>
      </section>
      <Card title={CARD.settings.title} which="settings" onChange={change}>
        <Facts facts={settingsFacts(app, upstreamTimeout, remoteRps)} ruled />
      </Card>
      <Card title={CARD.admin.title} which="admin-role" onChange={null}>
        <Facts facts={adminRoleFacts(app, holders)} ruled />
        <p className="mt-2.5 text-caption text-muted-foreground" data-admin-hint>{ADMIN_ROLE_HINT}</p>
      </Card>
      </div>
    </div>
  );
}
