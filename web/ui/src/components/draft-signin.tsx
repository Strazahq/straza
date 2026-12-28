import * as React from "react";
import { CheckIcon } from "lucide-react";
import { Chip } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { type Filled, type ForeignKey, type SignIn, VALUE_LABEL, type ValueKey, exampleOf, isOpen, keyExample, problemOf, textOf } from "@/lib/draft-values";
import type { SecretAsk } from "@/lib/drafts-model";
import { ADD_LATER, laterLine, laterListing, listingHint, secretHint } from "@/lib/drafts-words";
import { FILL_IN, FOREIGN_KEY, KEY, LISTING, USE_ACCOUNT, ofServer } from "@/lib/publish-words";
import { cn } from "@/lib/utils";
import { SECRET_HINT } from "@/lib/words";

// The values of a server's sign-in as the publish dialog asks for them: the
// ones its draft leaves open, its secret, and the listing credential of a
// server that pins an object type. The draft page draws the same value
// field in the server's card, and the Server authentication card of a live
// server the same block for a key of another account.

type Typing = Record<string, Partial<Record<ValueKey, { text: string; over: string }>>>;

// useTyping holds the text a person typed over the values of a draft's
// servers, each with the value it stood over. A text is dropped once the
// draft holds another value there, so it never hides what someone else
// wrote meanwhile.
export function useTyping() {
  const [typing, setTyping] = React.useState<Typing>({});
  return {
    typed: (s: SignIn): Filled => Object.fromEntries(Object.entries(typing[s.server] || {}).filter(([k, v]) => v.over === s.written[k as ValueKey]).map(([k, v]) => [k, v.text])),
    type: (s: SignIn, key: ValueKey, text: string) => setTyping((t) => ({ ...t, [s.server]: { ...t[s.server], [key]: { text, over: s.written[key] } } })),
  };
}

// ValueField is the field of one value. It says what the form's rule finds
// wrong once the person typed something, or tried to save.
export function ValueField({ sign, typed, name, field, tried, id, className, inputRef, onType, onEnter }: {
  sign: SignIn; typed: Filled; name: string; field: ValueKey; tried?: boolean; id?: string; className?: string; inputRef?: React.Ref<HTMLInputElement>; onType: (text: string) => void; onEnter?: () => void;
}) {
  const own = React.useId();
  const text = textOf(sign, typed, field);
  const open = isOpen(sign, typed, field);
  const problem = tried || (typed[field] !== undefined && text !== "") ? problemOf(sign, typed, field) : "";
  return (
    <span className="flex min-w-0 flex-1 flex-col gap-1">
      <Input
        ref={inputRef}
        id={id || own}
        value={text}
        placeholder={exampleOf(sign, field)}
        onChange={(e) => onType(e.target.value)}
        onKeyDown={onEnter ? (e) => { if (e.key === "Enter") onEnter(); } : undefined}
        autoComplete="off"
        spellCheck={false}
        aria-label={name}
        aria-invalid={!!problem || undefined}
        aria-describedby={problem ? own + "-say" : undefined}
        className={cn("h-8 placeholder:font-sans", text && "font-mono", open && "border-warn", className)}
        data-value={field}
      />
      {problem && <span id={own + "-say"} className="text-caption text-danger" data-value-problem>{problem}</span>}
    </span>
  );
}

// ForeignKeyBlock says that a key belongs to another account than the one
// its server names, and offers to take the account of the key. onUse is left
// out where the value cannot be changed here.
export function ForeignKeyBlock({ foreign, onUse }: { foreign: ForeignKey; onUse?: () => void }) {
  return (
    <div role="alert" className="flex flex-col gap-2 rounded-md border border-warn bg-warn-bg px-3.5 py-3 text-dense" data-foreign-key={foreign.key}>
      <p className="m-0 font-semibold text-foreground">{FOREIGN_KEY}</p>
      <dl className="m-0 grid grid-cols-[minmax(0,92px)_minmax(0,1fr)] gap-y-1">
        {[[KEY, foreign.account], [VALUE_LABEL[foreign.key], foreign.named]].map(([label, value]) => (
          <React.Fragment key={label}>
            <dt className="text-muted-foreground">{label}</dt>
            <dd className="m-0 font-mono text-caption leading-5 wrap-anywhere text-foreground">{value}</dd>
          </React.Fragment>
        ))}
      </dl>
      {onUse && <span><Button type="button" variant="outline" size="sm" onClick={onUse}>{USE_ACCOUNT}</Button></span>}
    </div>
  );
}

const ROW = "grid gap-x-4 gap-y-1.5 sm:grid-cols-[minmax(0,200px)_minmax(0,1fr)]";
const LABEL = "text-dense font-semibold text-foreground";
const LINK = "h-auto w-fit p-0 text-link has-[>svg]:px-0";

// Secret is the field of one value that is stored after the publish, with
// Add it later under it and what that means once it is picked.
function Secret({ field, label, name, help, example, value, later, consequence, onValue, onLater, children }: {
  field: string; label: string; name: string; help: string; example: string; value: string; later: boolean; consequence: string; onValue: (value: string) => void; onLater: (on: boolean) => void; children?: React.ReactNode;
}) {
  const id = React.useId();
  return (
    <div className={ROW} data-secret={field}>
      <span className="flex min-h-8 items-center gap-1.5 self-start"><label htmlFor={id} className={LABEL}>{label}</label><HelpTip label={name} text={help} /></span>
      <span className="flex min-w-0 flex-col gap-2">
        <Input id={id} type="password" value={value} placeholder={example} onChange={(e) => onValue(e.target.value)} disabled={later} autoComplete="off" spellCheck={false} aria-label={name} className={cn("h-8 placeholder:font-sans", value && "font-mono")} />
        {children}
        {(!value || later) && (
          <Button type="button" variant="link" className={LINK} aria-pressed={later} onClick={() => onLater(!later)}>{later && <CheckIcon aria-hidden="true" />}{ADD_LATER}</Button>
        )}
        {later && <p className="m-0 text-dense leading-snug text-text-2" data-later>{consequence}</p>}
      </span>
    </div>
  );
}

export type SignInProps = {
  server: string;
  // several says the draft asks values of more servers than one, whose
  // fields then carry the server's name for a screen reader.
  several: boolean;
  // sign holds the values to show, null for a server without any.
  sign: SignIn | null;
  typed: Filled;
  onType: (key: ValueKey, text: string) => void;
  ask: SecretAsk | null;
  // example is the example in the empty field of the secret.
  exampleFrom: SignIn | null;
  // agent is the agent that wrote the draft, which the help says never sees
  // a secret, or null when only people wrote it.
  agent: string | null;
  secrets: Record<string, string>;
  later: Record<string, boolean>;
  onSecret: (field: string, value: string) => void;
  onLater: (field: string, on: boolean) => void;
  foreign: ForeignKey | null;
};

// secretField and listingField key a server's two stored values in the
// dialog's state.
export const secretField = (server: string) => server;
export const listingField = (server: string) => server + "/listing";

export function SignInRows({ server, several, sign, typed, onType, ask, exampleFrom, agent, secrets, later, onSecret, onLater, foreign }: SignInProps) {
  const id = React.useId();
  const named = (label: string) => (several ? ofServer(label, server) : label);
  const stored = (field: string) => ({ field, value: secrets[field] || "", later: !!later[field], onValue: (v: string) => onSecret(field, v), onLater: (on: boolean) => onLater(field, on) });
  return (
    <div className="flex flex-col gap-3.5" data-sign-in={server}>
      {sign?.keys.map((key) => (
        <div key={key} className={ROW}>
          <span className="flex min-h-8 flex-wrap items-center gap-2 self-start">
            <label htmlFor={id + key} className={LABEL}>{VALUE_LABEL[key]}</label>
            {isOpen(sign, typed, key) && <Chip tone="warn" data-fill-in={key}>{FILL_IN}</Chip>}
          </span>
          <ValueField id={id + key} sign={sign} typed={typed} name={named(VALUE_LABEL[key])} field={key} onType={(text) => onType(key, text)} />
        </div>
      ))}
      {ask?.secret && (
        <Secret label={ask.takes.label} name={named(ask.takes.label)} help={(ask.takes.hint === SECRET_HINT ? "" : ask.takes.hint + " ") + secretHint(agent)} example={exampleFrom ? keyExample(exampleFrom) : ""} consequence={laterLine(server)} {...stored(secretField(server))}>
          {foreign && <ForeignKeyBlock foreign={foreign} onUse={sign ? () => onType(foreign.key, foreign.account) : undefined} />}
        </Secret>
      )}
      {ask?.listing && (
        <Secret label={LISTING} name={named(LISTING)} help={listingHint(ask.listing, agent)} example="" consequence={laterListing(server, ask.listing)} {...stored(listingField(server))} />
      )}
    </div>
  );
}
