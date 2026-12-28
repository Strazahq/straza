import * as React from "react";
import { BanIcon } from "lucide-react";
import { Pill } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import type { ProviderRow } from "@/lib/api";
import { SENT_AS } from "@/lib/manifest";
import { AUDIENCE, CLIENT_ID, FROM_FILE, GRANTS, GRANT_LABEL, HIDDEN, ISSUER, KEY_ID, SERVICE_TOKEN, SUBJECT, TOKEN_SCOPES, TOKEN_URL, type TokenKey, proofOf, tokenFields } from "@/lib/rest-wizard-words";
import { sentWords } from "@/lib/server-words";
import {
  AGENT_ROWS, BASIC_NOTE, CALLER_NOT_HERE, CREDENTIAL_CHOICES, ENV_WAY, NOT_AVAILABLE, NO_PROVIDER_YET, PROVIDERS_UNREAD, credentialSay, sendsWhat,
} from "@/lib/words";
import { FormRow, RadioRow, RowGroup } from "./parts";

// The credential choices as the Add MCP server wizard and the Change
// credential sheet of a server's page both draw them: one row per choice,
// the fields of the picked one under it.

// REST_CHOICES are the rows of a REST API server: a server's own token
// stands between one shared secret and the caller kinds.
export const REST_CHOICES = [...CREDENTIAL_CHOICES.slice(0, 2), SERVICE_TOKEN, ...CREDENTIAL_CHOICES.slice(2)];

// credentialOff says why a credential choice is not available on a server
// of the runtime kind, or "" when it is: a caller's own credential needs
// a remote or REST API server, and a sign-in needs an identity provider
// from a list that was read. providers is undefined while the list is
// still being read, which leaves a sign-in open.
export function credentialOff(kind: string, runtime: string, providers: ProviderRow[] | null | undefined): string {
  if (kind !== "token" && kind !== "oauth") return "";
  if (runtime !== "remote" && runtime !== "rest") return CALLER_NOT_HERE;
  if (kind === "oauth" && Array.isArray(providers) && providers.length === 0) return NO_PROVIDER_YET;
  if (kind === "oauth" && providers === null) return PROVIDERS_UNREAD;
  return "";
}

const OFF_PILL = "border border-dashed border-input bg-transparent px-[9px] py-px text-muted-foreground";
// CODE is a value in mono, as the server's page draws one.
const CODE = "rounded-md bg-muted px-1 font-mono text-caption text-foreground";

type Choice = { kind: string; label: string; fact: string };
// FileNote is what an OpenAPI file's reader said of the credential it led
// to, and the choice that credential is.
export type FileNote = { kind: string; text: string };
type RowsProps = { value: string; onPick: (kind: string) => void; off: (kind: string) => string; provider: string; choices?: Choice[]; note?: FileNote; children: React.ReactNode };

// CredentialRows is the four choices, or the choices a runtime lists: the
// label, the fact as a pill, the reason a choice is not available, and
// under the picked one the fields children holds. The picked one's short
// sentence sits behind the help icon beside its name. When the file's
// reader said something, the choice the file led to carries the pill from
// the file with the note behind its help icon.
export function CredentialRows({ value, onPick, off, provider, choices = CREDENTIAL_CHOICES, note, children }: RowsProps) {
  return (
    <RowGroup label="credential" value={value} onPick={onPick}>
      {choices.map((c) => {
        const why = off(c.kind);
        const on = value === c.kind;
        const file = note && note.kind === c.kind ? note.text : "";
        return (
          <RadioRow key={c.kind} value={c.kind} label={c.label} on={on} off={!!why} line={why}
            tip={on ? <HelpTip label={c.label} text={credentialSay(c.kind, provider)} /> : undefined}
            fact={why ? <Pill icon={BanIcon} className={OFF_PILL}>{NOT_AVAILABLE}</Pill> : (
              <>
                <Pill>{c.fact}</Pill>
                {file && <><Pill>{FROM_FILE}</Pill><HelpTip label={FROM_FILE} text={file} className="relative" /></>}
              </>
            )}>
            {on && children}
          </RadioRow>
        );
      })}
    </RowGroup>
  );
}

type SentAsProps = { keys: string[]; value: string; onPick: (v: string) => void; optionLabel?: (key: string) => string };

// SentAs is the row of how the secret travels: a picker of the ways keys
// offers, or the one way of a process runtime as a fact. optionLabel names
// an option the SENT_AS table does not have.
export function SentAs({ keys, value, onPick, optionLabel }: SentAsProps) {
  return (
    <FormRow label="Sent as">
      {keys.length === 1 && keys[0] === "env" ? (
        <div className="flex"><Pill>{ENV_WAY}</Pill></div>
      ) : (
        <Select value={value} onValueChange={onPick}>
          <SelectTrigger aria-label="sent as" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>{keys.map((k) => <SelectItem key={k} value={k}>{optionLabel ? optionLabel(k) : SENT_AS[k].label}</SelectItem>)}</SelectContent>
        </Select>
      )}
    </FormRow>
  );
}

type NameProps = { id: string; env: boolean; error?: string; input: React.ComponentProps<"input"> };

// SentName is the row of the name a named header or an environment
// variable needs, with the error under it when it is missing. input
// carries the value and its handlers.
export function SentName({ id, env, error, input }: NameProps) {
  return (
    <FormRow id={id} label={env ? "Variable name" : "Header name"} error={error}>
      <Input id={id} aria-label={env ? "variable name" : "header name"} placeholder={env ? "API_TOKEN" : "X-Api-Key"} spellCheck={false} autoComplete="off" className="font-mono"
        aria-invalid={!!error || undefined} aria-describedby={error ? id + "-say" : undefined} {...input} />
    </FormRow>
  );
}

type SendsProps = { sent: string; cred: string; headerName: string; envName: string };

// Sends is the row of the live preview of what travels with each call, in
// mono, with how to type a basic-auth secret.
export function Sends({ sent, cred, headerName, envName }: SendsProps) {
  return (
    <FormRow label="Sends" data-sends>
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-caption text-muted-foreground">
        <code className="min-w-0 rounded-md border border-border bg-secondary px-1.5 font-mono text-caption leading-5 text-foreground [overflow-wrap:anywhere]">{sendsWhat(sent, cred, headerName, envName)}</code>
        {sent === "basic" && <span>{BASIC_NOTE}</span>}
      </div>
    </FormRow>
  );
}

type AgentsProps = { kind: "token" | "oauth"; value: string; onPick: (v: string) => void; lineOf?: (row: { value: string; line: string }) => string };

// AgentsPicker is the row of what an agent with no credential of its own
// runs on, as small rows. Only the picked row says its line. lineOf words
// a row's line another way.
export function AgentsPicker({ kind, value, onPick, lineOf }: AgentsProps) {
  return (
    <FormRow label={"Agents with no " + (kind === "token" ? "token" : "sign-in") + " of their own"}>
      <RowGroup label="agents" value={value} onPick={onPick}>
        {AGENT_ROWS[kind].map((r) => (
          <RadioRow key={r.value} small value={r.value} label={r.name} on={value === r.value} line={value === r.value ? (lineOf ? lineOf(r) : r.line) : ""} />
        ))}
      </RowGroup>
    </FormRow>
  );
}

type TokenProps = {
  // id prefixes each field's id, and its line's id with -say after it.
  id: string;
  // input answers a text field's value and its handlers, and error what is
  // wrong with it. Both are asked for the fields of the picked grant only.
  input: (key: TokenKey) => React.ComponentProps<"input">;
  grant: string;
  onGrant: (grant: string) => void;
  error: (key: TokenKey) => string | undefined;
  // hidden names the fields whose stored value the server answered
  // masked and that are still empty.
  hidden?: string[];
  readOnly?: boolean;
  // secret is the wizard's row of the client secret or private key.
  secret?: React.ReactNode;
};

// TOKEN_ROWS holds the end of each field's id and its words.
const TOKEN_ROWS: Record<TokenKey, [slug: string, words: { label: string; hint: string; placeholder?: string; pill?: string }]> = {
  tokenUrl: ["token-url", TOKEN_URL],
  clientId: ["client-id", CLIENT_ID],
  tokenScopes: ["token-scopes", TOKEN_SCOPES],
  keyId: ["key-id", KEY_ID],
  issuer: ["issuer", ISSUER],
  subject: ["subject", SUBJECT],
  audience: ["audience", AUDIENCE],
};
// tokenRowId is the id of a field of a server's own token under the id its
// form gives.
export const tokenRowId = (id: string, key: TokenKey) => id + "-" + TOKEN_ROWS[key][0];

// ServiceTokenFields is the rows of a server's own token: the grant as a
// picker, because the fields depend on it, then the fields of the picked
// grant, each with its hint behind the help icon beside its label and what
// is wrong with it under it, then the wizard's secret row and how the token
// travels, as a fact. The picker offers a stored grant this console does
// not know as it is written, and draws no field for it.
export function ServiceTokenFields({ id, input, grant, onGrant, error, hidden = [], readOnly, secret }: TokenProps) {
  const [first] = React.useState(grant);
  const grants = [...new Set([...Object.keys(GRANTS), first, grant])];
  return (
    <>
      <FormRow label={GRANT_LABEL} tip={proofOf(grant).hint}>
        <Select value={grant} onValueChange={onGrant} disabled={readOnly}>
          <SelectTrigger aria-label="proves itself with" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>{grants.map((g) => <SelectItem key={g} value={g}>{proofOf(g).option}</SelectItem>)}</SelectContent>
        </Select>
      </FormRow>
      {tokenFields(grant).map((key) => {
        const fid = tokenRowId(id, key);
        const words = TOKEN_ROWS[key][1];
        const wrong = error(key);
        const pills = <>{words.pill && <Pill>{words.pill}</Pill>}{hidden.includes(key) && <Pill data-hidden-field={words.label}>{HIDDEN}</Pill>}</>;
        return (
          <FormRow key={key} id={fid} label={words.label} pills={pills} tip={words.hint} error={wrong}>
            <Input id={fid} placeholder={words.placeholder} spellCheck={false} autoComplete="off" className="font-mono" readOnly={readOnly}
              aria-invalid={!!wrong || undefined} aria-describedby={wrong ? fid + "-say" : undefined} {...input(key)} />
          </FormRow>
        );
      })}
      {secret}
      <FormRow label="Sent as">
        <div><code className={CODE}>{sentWords({ kind: "service_token" })}</code></div>
      </FormRow>
    </>
  );
}
