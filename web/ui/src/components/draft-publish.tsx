import * as React from "react";
import { Loader2Icon } from "lucide-react";
import { ChangeChip, Pill } from "@/components/chip";
import { RuleTags } from "@/components/draft-checks";
import { type Control, Address, FilesSection, ObjectName, Others, Section, objectsOf, proposerAgent } from "@/components/draft-confirm";
import { HoldersPill, ObjectTag } from "@/components/draft-parts";
import { BOX } from "@/components/draft-rows";
import { type OnChecked, SecretRunView, useSecretRun } from "@/components/draft-secrets";
import { SignInRows, listingField, secretField, useTyping } from "@/components/draft-signin";
import { Body as Scroll, Foot, Head, WINDOW } from "@/components/draft-window";
import { RefusedError, StoredNote } from "@/components/error-state";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import type { ApiError, Draft, DraftAnswer, DraftDetail, DraftPublished, DraftVerdict } from "@/lib/api";
import { actsOf, affectedOf, asksNothingNew, oneServer, openActs } from "@/lib/draft-acts";
import { errorLines, refusedLines } from "@/lib/draft-save";
import { type Filled, type SignIn, VALUE_LABEL, changesOf, foreignKey, itemsWith, openKeys, revisable, signInOf } from "@/lib/draft-values";
import { publishDraft, refusalOf, updateDraft } from "@/lib/drafts-api";
import { type Acks, bodyOf, changeCounts, iconKind, objectOf, publishBody, roleOf, secretAsks } from "@/lib/drafts-model";
import { CANCEL, GROUP, NOT_PUBLISHED, PUBLISH, answered, notSent, publishedToast, sponsorLine, undoLine } from "@/lib/drafts-words";
import { notify } from "@/lib/notify";
import { ANOTHER_ADMIN, DRAFT_CHANGED, LISTING, SIGN_IN, haveRoles, kindCount, newAddresses, noMatch, ofServer, openLine, publishServer, publishTitle } from "@/lib/publish-words";
import { snapshot } from "@/lib/session";

// The publish dialog of a draft, shared by the review page and the editors'
// Save and publish. It shows what a publish does as rows: the addresses a
// server sends to, the files it may send, what every other line widens, and
// on the review page the values its sign-in still needs. It keeps Publish
// off until nothing is open. It sends back each line's key and typed text
// and the digest of the verdict on screen, and shows every refusal as the
// server answered it: publish is the server's decision, and this dialog
// only collects the confirmations.

export type DraftPublishProps = {
  draft: Draft;
  // verdict is the reading the person reviewed; its keys and digest travel
  // back in the publish.
  verdict: DraftVerdict;
  // live is the draft's live state, which tells a policy the draft turns
  // back on. Only the review page has it.
  live?: DraftDetail["live"];
  open: boolean;
  onOpenChange: (open: boolean) => void;
  // onClosed runs once the dialog is gone, so a caller that opens it with
  // no trigger can put focus back on the button that opened it.
  onClosed?: () => void;
  // onPublished takes the answer of a publish that landed. stays marks one
  // after which the dialog stays open to store the values it was given,
  // so the caller shows the answer and leaves the dialog open.
  onPublished: (answer: DraftPublished, stays?: boolean) => void;
  // onVerdict takes the verdict a 409 carries, so the page shows a line
  // that appeared since the check before the next try.
  onVerdict?: (verdict: DraftVerdict) => void;
  // onRefused takes every refused publish after the dialog shows it, so an
  // editor can close the dialog on a draft that waits for someone else.
  onRefused?: (err: ApiError) => void;
  // title replaces "Publish draft {id}" for an editor's Save and publish,
  // whose person never saw the draft's id. A draft about one server is
  // titled by that server instead.
  title?: string;
  // warnings lists the verdict's warnings above the rows, for an editor's
  // Save and publish, which has no review page above the dialog.
  warnings?: boolean;
  // quiet leaves the toast after a publish to the caller, whose toast
  // carries Undo.
  quiet?: boolean;
  // onChecked turns on the secrets of Sign-in, which asks for each value a
  // new server needs and nothing stores yet, and stores and checks them
  // once the publish lands. It takes each server after its check. Only the
  // review page passes it: the Add MCP server wizard asks for its secret
  // in a step of its own.
  onChecked?: OnChecked;
  // onRevised turns on the fields of the values a draft leaves open and
  // takes the revision that holds what was typed into them. stays says the
  // dialog waits for the person, because the revision asks something new.
  onRevised?: (answer: DraftAnswer, stays: boolean) => void;
  // typing is the page's own text over those values, so one typed on the
  // page and not saved yet stands in the dialog too.
  typing?: ReturnType<typeof useTyping>;
  // onMoved runs when someone else changed the draft meanwhile, so the page
  // reads it again.
  onMoved?: () => void;
  // secondPerson says an author of the draft may not publish what widens
  // access, and filledIn that this person filled in a value before.
  secondPerson?: boolean;
  filledIn?: boolean;
};

const NO_ACKS: Acks = { ticked: {}, typed: {} };
// FOCUS_RING rings Cancel on any focus. The dialog opens from a mouse press
// and focuses Cancel from code, which a browser does not treat as
// focus-visible, so the button's own ring would stay off.
const FOCUS_RING = "focus:border-ring focus:ring-[3px] focus:ring-ring/50";

// sponsoredAgent is an agent author of the draft that the person
// publishing it sponsors, the case where a borrowed login matters and
// second-person publishing bars the sponsor, or null.
function sponsoredAgent(draft: Draft): string | null {
  const me = snapshot()?.user || "";
  return (me && draft.authors.find((p) => p.agent && p.sponsor === me)?.username) || null;
}

// Chips say what the draft does by its objects, then who holds its roles.
function Chips({ detail }: { detail: DraftDetail }) {
  const counts = changeCounts(detail.draft.items, detail.live);
  const who = affectedOf(detail);
  return (
    <DialogDescription asChild>
      <div className="flex flex-wrap items-center gap-2" data-publish-chips>
        {[...new Set(counts.map((n) => n.what))].map((what) => (
          <React.Fragment key={what}>
            <ChangeChip change={what} />
            {counts.filter((n) => n.what === what).map((n) => <Pill key={n.kind}>{kindCount(n.kind, n.n)}</Pill>)}
          </React.Fragment>
        ))}
        {who && who.people !== null && <Pill data-affected>{haveRoles(who.people, who.roles)}</Pill>}
        {who?.each.map((r) => (
          <React.Fragment key={r.role}>
            <ObjectTag kind={iconKind("Role", roleOf(detail.draft.items.find((x) => x.kind === "Role" && x.name === r.role)?.doc))} name={r.role} />
            <HoldersPill n={r.n} />
          </React.Fragment>
        ))}
      </div>
    </DialogDescription>
  );
}

const NO_CHECKS: OnChecked = () => undefined;

function Body({ draft, verdict, live, onOpenChange, onPublished, onVerdict, onRefused, title, warnings, quiet, onChecked, onRevised, typing: shared, onMoved, secondPerson, filledIn }: Omit<DraftPublishProps, "open">) {
  const [acks, setAcks] = React.useState<Acks>(NO_ACKS);
  // A new verdict, such as the one a 409 carries, can add a line to a row
  // the person already confirmed, so every act starts again.
  const [digest, setDigest] = React.useState(verdict.risk_digest);
  if (digest !== verdict.risk_digest) {
    setDigest(verdict.risk_digest);
    setAcks(NO_ACKS);
  }
  const [busy, setBusy] = React.useState(false);
  const [refusal, setRefusal] = React.useState<string | null>(null);
  const [moved, setMoved] = React.useState(false);
  // secrets holds each secret typed until the click, later the fields left
  // for later, and dropped counts the secrets a refused publish dropped.
  const [secrets, setSecrets] = React.useState<Record<string, string>>({});
  const [later, setLater] = React.useState<Record<string, boolean>>({});
  const [dropped, setDropped] = React.useState(0);
  const own = useTyping();
  const typing = shared || own;
  const run = useSecretRun(onChecked || NO_CHECKS);
  const hint = React.useId();

  const detail: DraftDetail = { draft, verdict, live: live || {}, revisions: [], may_publish: true };
  const acts = actsOf(draft, verdict.risks);
  const asks = onChecked ? secretAsks(draft, verdict) : [];
  // A server shows the values of its own token when one is open in the
  // draft or its secret is asked.
  const signs = draft.items.map(signInOf).filter((s) => s !== null);
  const editable = !!onRevised && revisable(draft);
  const parts = draft.items.filter((it) => it.kind === "App").map((it) => {
    const sign = signs.find((s) => s.server === it.name) || null;
    const ask = asks.find((a) => a.name === it.name) || null;
    const typed = sign ? typing.typed(sign) : {};
    const shown = editable && sign && (openKeys(sign, {}).length > 0 || ask?.secret) ? sign : null;
    const secret = secrets[secretField(it.name)] || "";
    const foreign = ask?.secret && sign && secret && !later[secretField(it.name)] ? foreignKey(sign, typed, secret) : null;
    const mine = acts.filter((a) => a.lines[0].object === objectOf(it));
    return {
      name: it.name, ask, sign, shown, typed, foreign,
      hosts: mine.filter((a) => a.host), files: mine.filter((a) => a.files),
      others: mine.filter((a) => !a.host && !a.files && objectsOf(a).length === 1),
    };
  });
  const several = parts.length > 1;
  const inPart = new Set(parts.flatMap((p) => [...p.hosts, ...p.files, ...(several ? p.others : [])]));
  const rest = acts.filter((a) => !inPart.has(a));

  // What is still open, in the order the dialog shows it, and the first key
  // that belongs to another account.
  const label = (word: string, server: string) => (several ? ofServer(word, server) : word);
  const unanswered = (field: string) => !later[field] && !secrets[field];
  const openParts = [
    ...openActs(acts, acks),
    ...parts.flatMap((p) => [
      ...(p.shown ? openKeys(p.shown, p.typed).map((k) => label(VALUE_LABEL[k], p.name)) : []),
      ...(p.ask?.secret && unanswered(secretField(p.name)) ? [label(p.ask.takes.label, p.name)] : []),
      ...(p.ask?.listing && unanswered(listingField(p.name)) ? [label(LISTING, p.name)] : []),
    ]),
  ];
  const foreign = parts.find((p) => p.foreign);
  const changes = Object.fromEntries(parts.filter((p) => p.shown).map((p) => [p.name, changesOf(p.shown as SignIn, p.typed)]).filter(([, c]) => Object.keys(c).length > 0)) as Record<string, Filled>;
  const changed = Object.keys(changes).length > 0;
  // With a second person needed, whoever fills in a value may no longer
  // publish what widens access.
  const held = !!secondPerson && acts.length > 0 && (!!filledIn || changed);
  const foot = foreign?.foreign ? noMatch(label(VALUE_LABEL[foreign.foreign.key], foreign.name)) : openLine(openParts);
  const off = openParts.length > 0 || !!foreign || held;

  const fail = (err: ApiError, message: string) => {
    if (err.status !== 401) setRefusal(message);
  };

  // publish sends the confirmations. A value typed over the draft is saved
  // as a revision first, and that revision is published only when it asks
  // nothing the person has not confirmed. With secrets to store, the dialog
  // shows the run's rows at once and takes each secret out of its state, so
  // a secret lives in the run alone and goes out only once the publish
  // landed.
  const publish = async () => {
    if (busy || off) return;
    setBusy(true);
    setRefusal(null);
    setMoved(false);
    setDropped(0);
    let body = publishBody(draft.revision, verdict, acts, acks);
    if (changed) {
      try {
        const answer = await updateDraft(draft.id, { revision: draft.revision, items: itemsWith(draft, changes) });
        const refused = refusedLines(answer.verdict);
        const same = !refused.length && asksNothingNew(answer.verdict, acts, acks);
        // The confirmations stand for a revision that asks nothing new, so a
        // publish refused after it does not ask for them again.
        if (same) setDigest(answer.verdict.risk_digest);
        onRevised?.(answer, !same);
        if (!same) {
          setBusy(false);
          if (refused.length) setRefusal(refused.join(" "));
          else setMoved(true);
          return;
        }
        body = bodyOf(answer.draft.revision, answer.verdict, answer.verdict.risks || []);
      } catch (e) {
        const err = e as ApiError;
        setBusy(false);
        fail(err, err.unreachable ? answered(err) : errorLines(err).join(" "));
        if (err.status === 409) onMoved?.();
        return;
      }
    }
    const take = (asked: boolean, field: string) => (asked && !later[field] ? secrets[field] : null);
    const sends = asks.map((a) => ({ ask: a, secret: take(a.secret, secretField(a.name)), listing: take(!!a.listing, listingField(a.name)) }));
    const count = sends.reduce((n, x) => n + (x.secret !== null ? 1 : 0) + (x.listing !== null ? 1 : 0), 0);
    const stays = count > 0;
    setSecrets({});
    if (stays) run.begin(sends.map((x) => ({ ask: x.ask, secret: x.secret !== null, listing: x.listing !== null })), PUBLISH);
    try {
      const answer = await publishDraft(draft.id, body);
      // A dialog that stays says the draft is live in its own title once the
      // run ends, so only a dialog that closes leaves it to a toast.
      if (!quiet && !stays) notify.ok(publishedToast(draft.id));
      if (stays) {
        onPublished(answer, true);
        void run.start(sends);
      } else {
        onPublished(answer);
      }
    } catch (e) {
      const err = e as ApiError;
      run.reset();
      if (err.status === 401) return;
      // A publish nobody answered may have landed, so the line that says
      // nothing was published stays for a refusal the server answered.
      if (!err.unreachable) setDropped(count);
      const said = refusalOf(err);
      if (said && said.verdict && onVerdict) onVerdict(said.verdict);
      setRefusal(answered(err));
      onRefused?.(err);
    } finally {
      setBusy(false);
    }
  };

  const agent = proposerAgent(draft);
  const sponsors = sponsoredAgent(draft);
  const me = snapshot()?.user || "";
  const server = oneServer(detail);
  const c: Control = {
    acks,
    onTick: (id, on) => setAcks((a) => ({ ...a, ticked: { ...a.ticked, [id]: on } })),
    onType: (id, text) => setAcks((a) => ({ ...a, typed: { ...a.typed, [id]: text } })),
  };
  if (run.runs) return <SecretRunView id={draft.id} run={run} onClose={() => onOpenChange(false)} />;

  const sections = (p: (typeof parts)[number]) => (
    <>
      {p.hosts.length > 0 && <Section title={newAddresses(p.hosts.length)}><div className={BOX}>{p.hosts.map((a) => <Address key={a.id} d={draft} a={a} c={c} />)}</div></Section>}
      {p.files.map((a) => <FilesSection key={a.id} d={draft} a={a} c={c} />)}
      {(p.shown || p.ask) && (
        <Section title={SIGN_IN}>
          <SignInRows
            server={p.name} several={several} sign={p.shown} typed={p.typed} ask={p.ask} exampleFrom={p.sign} agent={agent} secrets={secrets} later={later} foreign={p.foreign}
            onType={(key, text) => p.sign && typing.type(p.sign, key, text)}
            onSecret={(field, value) => setSecrets((v) => ({ ...v, [field]: value }))}
            onLater={(field, on) => {
              setLater((l) => ({ ...l, [field]: on }));
              if (on) setSecrets((v) => ({ ...v, [field]: "" }));
            }}
          />
        </Section>
      )}
    </>
  );

  return (
    <>
      <Head>
        <DialogTitle className="min-w-0 text-title leading-snug wrap-anywhere">{server ? publishServer(server) : title || publishTitle(draft.id)}</DialogTitle>
        <Chips detail={detail} />
      </Head>
      <Scroll>
        {warnings && (verdict.warnings || []).length > 0 && (
          <div className="flex flex-col gap-1.5" data-warnings>
            <p className="m-0 text-caption font-semibold text-muted-foreground">{GROUP.warning}</p>
            {/* Two warnings of one code and object share a key, so the row key adds the count of earlier ones. */}
            {verdict.warnings.map((f, i, all) => <p key={f.key + "#" + all.slice(0, i).filter((g) => g.key === f.key).length} className="m-0 border-l-[3px] border-warn bg-card px-3 py-2 text-dense leading-relaxed text-text-2">{f.sentence}<RuleTags detail={detail} line={f} className="mt-1.5" /></p>)}
          </div>
        )}
        {parts.filter((p) => p.hosts.length || p.files.length || p.shown || p.ask || (several && p.others.length)).map((p) => (several ? (
          <section key={p.name} aria-label={p.name} className="flex flex-col gap-4 border-b border-border pb-5 last:border-b-0 last:pb-0" data-server-part={p.name}>
            <ObjectName object={"App/" + p.name} lines={[]} detail={detail} me={me} />
            {sections(p)}
            {p.others.length > 0 && <Others acts={p.others} c={c} detail={detail} me={me} plainName />}
          </section>
        ) : <React.Fragment key={p.name}>{sections(p)}</React.Fragment>))}
        {rest.length > 0 && <Others acts={rest} c={c} detail={detail} me={me} />}
        {/* A draft that only adds objects has no old version to publish again. */}
        {acts.length > 0 && draft.items.some((it) => it.existed) && <p className="m-0 text-dense text-muted-foreground" data-undo>{undoLine(acts.some((a) => a.kind !== "tick"))}</p>}
        {sponsors && <p className="m-0 text-dense leading-relaxed text-text-2" data-sign>{sponsorLine(sponsors, acts.length > 0)}</p>}
      </Scroll>
      {(refusal || moved || held) && (
        <div className="flex flex-col gap-2 border-t border-border px-5 py-3">
          {refusal && <RefusedError subject={PUBLISH} heading={NOT_PUBLISHED} message={refusal}>{dropped ? notSent(dropped) : null}</RefusedError>}
          {moved && <StoredNote said={DRAFT_CHANGED} />}
          {held && <p className="m-0 text-dense text-warn" data-another-admin>{ANOTHER_ADMIN}</p>}
        </div>
      )}
      <Foot>
        <span id={hint} className="min-w-0 basis-full text-dense text-muted-foreground sm:flex-1 sm:basis-0" data-open>{foot}</span>
        <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy} className={FOCUS_RING} data-cancel>{CANCEL}</Button>
        <Button onClick={() => void publish()} disabled={busy || off} aria-describedby={foot ? hint : undefined} data-publish>{busy && <Loader2Icon className="animate-spin" />}{PUBLISH}</Button>
      </Foot>
    </>
  );
}

export function DraftPublish({ open, onClosed, ...rest }: DraftPublishProps) {
  return (
    <Dialog open={open} onOpenChange={rest.onOpenChange}>
      <DialogContent
        className={WINDOW}
        data-draft-publish={rest.draft.id}
        onOpenAutoFocus={(e) => {
          e.preventDefault();
          (e.currentTarget as HTMLElement).querySelector<HTMLButtonElement>("[data-cancel]")?.focus();
        }}
        onCloseAutoFocus={onClosed ? (e) => { e.preventDefault(); onClosed(); } : undefined}
      >
        <Body {...rest} />
      </DialogContent>
    </Dialog>
  );
}
