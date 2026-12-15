import type * as React from "react";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { AgentsPicker, CredentialRows, REST_CHOICES, Sends, SentAs, SentName, ServiceTokenFields, type TokenKey, credentialOff } from "@/components/wizard/credential-parts";
import { MISSING } from "@/components/wizard/form-schema";
import { CAPS, ERROR, Fold, FormRow, HINT } from "@/components/wizard/parts";
import type { ManifestDoc, ProviderRow } from "@/lib/api";
import { SHARED_LINE, keepAsWritten } from "@/lib/change-words";
import { HTTP_SENT, SENT_AS, TOKEN_SENT } from "@/lib/manifest";
import { type CredentialEdit, defaultSent, readCredential } from "@/lib/manifest-edit";
import { headerProblem } from "@/lib/rest-model";
import { clientIdProblem, scopesProblem, tokenUrlProblem } from "@/lib/rest-wizard-words";
import { headerMissing } from "@/lib/rest-words";
import { sentWords } from "@/lib/server-words";
import { ONLY_GLOBAL_CHANGES_TOKEN, ONLY_GLOBAL_SETS_TOKEN, credentialMore } from "@/lib/runtime-words";
import { adminAreas } from "@/lib/session";
import { ENV_WARNING, ENV_WARNING_SHORT, HOW_THIS_WORKS, oauthMore } from "@/lib/words";
import { type Miss, sayOf } from "./server-change-connection";

// credentialMisses lists what the Credential card of a server of the
// runtime kind cannot save without, in the order the card draws it. A REST
// API server checks a named header as strazad does, since Straza itself
// sends the request with that header. A field of a server's own token
// that stays empty over a masked stored value keeps that value, so it
// misses nothing.
export function credentialMisses(c: CredentialEdit, runtime: string): Miss[] {
  const out: Miss[] = [];
  if (c.kind === "static" || c.kind === "token") {
    const header = runtime === "rest" ? headerProblem(c.headerName) : c.headerName.trim() ? "" : headerMissing(c.kind);
    if (c.sent === "header" && header) out.push({ id: "cs-header", text: header });
    if (c.sent === "env" && !c.envName.trim()) out.push({ id: "cs-envname", text: MISSING.envName });
  }
  if (c.kind === "oauth" && !c.provider) out.push({ id: "cs-provider", text: MISSING.provider });
  if (c.kind === "service_token") {
    const kept = (key: string, value: string) => value === "" && c.hidden.includes(key);
    const url = kept("tokenUrl", c.tokenUrl) ? "" : tokenUrlProblem(c.tokenUrl);
    const client = kept("clientId", c.clientId) ? "" : clientIdProblem(c.clientId);
    const scopes = kept("tokenScopes", c.tokenScopes) ? "" : scopesProblem(c.tokenScopes);
    if (url) out.push({ id: "cs-token-url", text: url });
    if (client) out.push({ id: "cs-client-id", text: client });
    if (scopes) out.push({ id: "cs-token-scopes", text: scopes });
  }
  return out;
}

type Props = { base: ManifestDoc; c: CredentialEdit; set: (patch: Partial<CredentialEdit>) => void; misses: Miss[]; providers: ProviderRow[] | null | undefined };

// CredentialFields is the Credential card's sheet: the rows of the Add
// wizard's Credential step, the rows of its REST API way on a REST API
// server, the picked row's fields under it, and the long form under a
// fold. The installed kind is never off. A template the sent-as picker
// cannot write stays offered as "Keep as written" while the kind is the
// installed one. A server's own admin, whom strazad refuses a change to or
// from a server's own token, sees that row off on a REST API server of
// another kind, and every other row off and the token's fields read-only
// on a server that has one. The session's standing is the one the server
// page reads for its doors.
export function CredentialFields({ base, c, set, misses, providers }: Props) {
  const runtime = base.straza?.runtime?.kind || "remote";
  const http = runtime === "remote" || runtime === "rest";
  const was = readCredential(base);
  const installed = base.straza?.credential;
  const provs = providers || [];
  const names = provs.map((p) => p.name);
  if (was.provider && !names.includes(was.provider)) names.unshift(was.provider);
  const prov = provs.find((p) => p.name === c.provider);
  const redirect = (prov && prov.redirect_uri) || "the redirect URI";
  const areas = adminAreas();
  const tokenHeld = runtime === "rest" && areas !== null && !areas.apps;
  const offLine = (kind: string) => {
    if (kind === was.kind) return "";
    if (tokenHeld && was.kind === "service_token") return ONLY_GLOBAL_CHANGES_TOKEN;
    if (tokenHeld && kind === "service_token") return ONLY_GLOBAL_SETS_TOKEN;
    return credentialOff(kind, runtime, providers);
  };
  const keepable = was.sent === "keep" && c.kind === was.kind && !!installed?.inject;

  // pick moves to another card. The installed kind comes back as
  // installed. Another kind starts on a sent-as choice that fits the
  // runtime and, for a sign-in, on the first provider and its scopes.
  const pick = (kind: string) => {
    if (kind === c.kind || offLine(kind)) return;
    if (kind === was.kind) { set(was); return; }
    const patch: Partial<CredentialEdit> = { kind };
    const fits = http ? HTTP_SENT.includes(c.sent) : c.sent === "env";
    if (!fits) patch.sent = defaultSent(runtime);
    if (kind === "oauth" && !c.provider && provs[0]) { patch.provider = provs[0].name; patch.scopes = (provs[0].scopes || []).join(" "); }
    set(patch);
  };

  // sentAs is the rows of the Sent as picker, the name a header or a
  // variable needs, and what Sends.
  const sentAs = () => {
    const keys = [...(keepable ? ["keep"] : []), ...(http ? (c.kind === "token" ? TOKEN_SENT : HTTP_SENT) : ["env"])];
    const named = c.sent === "header" ? "cs-header" : c.sent === "env" ? "cs-envname" : "";
    const env = c.sent === "env";
    return (
      <>
        <SentAs keys={keys} value={c.sent} onPick={(v) => set({ sent: v })}
          optionLabel={(k) => (k === "keep" && installed?.inject ? keepAsWritten(installed.inject.name || "", installed.inject.template || "") : SENT_AS[k].label)} />
        {named && (
          <SentName id={named} env={env} error={sayOf(misses, named)}
            input={{ value: env ? c.envName : c.headerName, onChange: (e) => set(env ? { envName: e.target.value } : { headerName: e.target.value }) }} />
        )}
        {c.sent === "keep"
          ? <FormRow label="Sends"><p id="cs-sent-say" className={HINT}>{sentWords(installed)}</p></FormRow>
          : <Sends sent={c.sent} cred={c.kind} headerName={c.headerName} envName={c.envName} />}
      </>
    );
  };

  const agents = (kind: "token" | "oauth") => (
    <AgentsPicker kind={kind} value={c.agents} onPick={(v) => set({ agents: v })} lineOf={(r) => (r.value === "shared" ? SHARED_LINE[kind] : r.line)} />
  );

  let fields: React.ReactNode = null;
  if (c.kind === "static") {
    fields = (
      <>
        <div>{sentAs()}</div>
        {c.sent === "env" && <p className="m-0 rounded-md border border-warn/40 bg-warn-bg px-3 py-2 text-caption leading-snug text-foreground">{ENV_WARNING_SHORT}</p>}
      </>
    );
  } else if (c.kind === "token") {
    fields = <div>{sentAs()}{agents("token")}</div>;
  } else if (c.kind === "oauth") {
    const error = sayOf(misses, "cs-provider");
    fields = (
      <div>
        <FormRow label="Identity provider">
          <Select value={c.provider} onValueChange={(v) => { const q = provs.find((x) => x.name === v); set({ provider: v, scopes: ((q && q.scopes) || []).join(" ") }); }}>
            <SelectTrigger id="cs-provider" aria-label="identity provider" className="w-full" aria-invalid={!!error || undefined} aria-describedby="cs-provider-say"><SelectValue placeholder="Pick an identity provider" /></SelectTrigger>
            <SelectContent>{names.map((n) => <SelectItem key={n} value={n}>{n}</SelectItem>)}</SelectContent>
          </Select>
          {error
            ? <p id="cs-provider-say" className={ERROR}>{error}</p>
            : <p id="cs-provider-say" className={HINT}>Register <code className="font-mono text-foreground [overflow-wrap:anywhere]">{redirect}</code>{" at " + (c.provider || "the provider") + "."}</p>}
        </FormRow>
        <FormRow id="cs-scopes" label="Scopes" tip="The provider's default, editable. Space-separated.">
          <Input id="cs-scopes" spellCheck={false} autoComplete="off" className="font-mono" value={c.scopes} onChange={(e) => set({ scopes: e.target.value })} />
        </FormRow>
        {agents("oauth")}
      </div>
    );
  } else if (c.kind === "service_token") {
    const input = (key: TokenKey) => ({ value: c[key], onChange: (e: React.ChangeEvent<HTMLInputElement>) => set({ [key]: e.target.value }) });
    fields = (
      <div>
        <ServiceTokenFields id="cs" inputs={{ tokenUrl: input("tokenUrl"), clientId: input("clientId"), tokenScopes: input("tokenScopes") }} grant={c.grant} onGrant={(grant) => set({ grant })}
          errors={{ tokenUrl: sayOf(misses, "cs-token-url"), clientId: sayOf(misses, "cs-client-id"), tokenScopes: sayOf(misses, "cs-token-scopes") }}
          hidden={c.hidden.filter((k) => c[k as TokenKey] === "")} readOnly={tokenHeld} />
      </div>
    );
  }

  const more = c.kind === "oauth" ? oauthMore(c.provider, redirect, runtime) : credentialMore(c.kind, runtime) + (c.kind === "static" && c.sent === "env" ? " " + ENV_WARNING : "");

  return (
    <div className="flex flex-col gap-2">
      <span className={CAPS}>What the server sees</span>
      <CredentialRows value={c.kind} onPick={pick} off={offLine} provider={c.provider || (provs[0] ? provs[0].name : "")} choices={runtime === "rest" ? REST_CHOICES : undefined}>
        {fields && <div className="grid gap-3.5 [&>*]:min-w-0" data-credential-box>{fields}</div>}
      </CredentialRows>
      <Fold title={HOW_THIS_WORKS}>
        <p className="m-0 max-w-[75ch] px-3.5 py-2.5 text-dense leading-relaxed text-text-2">{more}</p>
      </Fold>
    </div>
  );
}
