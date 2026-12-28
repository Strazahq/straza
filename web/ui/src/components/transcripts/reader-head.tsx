import * as React from "react";
import { EllipsisIcon } from "lucide-react";
import { Button, buttonVariants } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { BackLink } from "@/components/transcripts/reader-list";
import { LiveMark } from "@/components/transcripts/reader-exchange";
import { PageLink } from "@/components/user-parts";
import type { ApiError } from "@/lib/api";
import { COPIED } from "@/lib/audit-words";
import { copyText } from "@/lib/clipboard";
import type { Conversation, ConversationDetail, Turn } from "@/lib/conversations";
import { notify } from "@/lib/notify";
import { exportLines, exportText } from "@/lib/reader-export";
import type { Subagent } from "@/lib/reader-model";
import {
  COPY_ID, EXPORT_LINES, EXPORT_OR_COPY, EXPORT_TEXT, LIVE, OPEN_IN_AUDIT, OPEN_SESSION, PARTLY_MASKED, RUNNING, SUBJECT_CONVERSATION,
  clocks, harnessName, onMachine, spanWords, sponsorIs, subagentOf, titleOf, untilNow, userOf,
} from "@/lib/reader-words";
import { readFailed } from "@/lib/say";
import { modeWord } from "@/lib/transcript-words";
import { cn, downloadText } from "@/lib/utils";
import { absTime } from "@/lib/words";

const BUTTON = "border-border px-2.5 text-caption font-normal text-text-2 dark:border-border";

// Actions are the ways out of the conversation. all reads every turn of it,
// which an export needs and the page may not have read yet. The newest
// session is the one that opens.
function Actions({ detail, sessions, audit, all }: { detail: ConversationDetail; sessions: boolean; audit: boolean; all: () => Promise<Turn[]> }) {
  const [busy, setBusy] = React.useState(false);
  const sessionsOf = detail.sessions || [];
  const newest = sessionsOf.length ? sessionsOf[sessionsOf.length - 1].id : detail.id;
  const save = async (ending: string, type: string, write: (turns: Turn[], username: string | undefined) => string) => {
    setBusy(true);
    try {
      downloadText("straza-conversation-" + detail.id + ending, write(await all(), detail.username), type);
    } catch (e) {
      const err = e as ApiError;
      if (err.status !== 401) notify.failed(readFailed(SUBJECT_CONVERSATION, err));
    } finally {
      setBusy(false);
    }
  };
  const link = cn(buttonVariants({ variant: "outline", size: "sm" }), BUTTON);
  return (
    <span className="flex gap-2">
      {sessions && <PageLink to="sessions" rest={[newest]} className={link} data-open-session={newest}>{OPEN_SESSION}</PageLink>}
      {audit && <PageLink to="audit" rest={[newest]} className={link} data-open-audit={newest}>{OPEN_IN_AUDIT}</PageLink>}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="outline" size="icon-sm" className="border-border text-text-2 dark:border-border" aria-label={EXPORT_OR_COPY} title={EXPORT_OR_COPY} data-reader-menu><EllipsisIcon /></Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem disabled={busy} onSelect={() => void save(".txt", "text/plain", exportText)}>{EXPORT_TEXT}</DropdownMenuItem>
          <DropdownMenuItem disabled={busy} onSelect={() => void save(".jsonl", "application/x-ndjson", exportLines)}>{EXPORT_LINES}</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => copyText(detail.id, COPIED)}>{COPY_ID}</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </span>
  );
}

// maskWord says whether the text was recorded with its secrets masked, and
// nothing when it was not.
function maskWord(turns: Turn[]): string {
  const masked = turns.filter((t) => t.mode !== "verbatim").length;
  return masked === 0 ? "" : masked === turns.length ? modeWord("redact") : PARTLY_MASKED;
}

type Props = {
  // c is the conversation's row of the list until its detail is read.
  c: Conversation | null;
  detail: ConversationDetail | null;
  turns: Turn[];
  sub: Subagent | null;
  onBack: () => void;
  title: React.Ref<HTMLHeadingElement>;
  sessions: boolean;
  audit: boolean;
  all: () => Promise<Turn[]>;
};

// ReaderHead names the conversation, or the subagent that is open, and says
// whose it is, where it ran and when. The title takes the focus from the
// script alone, for a screen reader, so it draws no focus line.
export function ReaderHead({ c, detail, turns, sub, onBack, title, sessions, audit, all }: Props) {
  if (!c) return null;
  const name = sub ? sub.name : titleOf(c);
  const harness = harnessName(c.harness);
  const mask = maskWord(turns);
  const facts: React.ReactNode[] = sub
    ? [subagentOf(harness), <span title={absTime(sub.from) + " to " + absTime(sub.to)}>{sub.running ? untilNow(sub.from) : clocks(sub.from, sub.to)}</span>, sub.running && <LiveMark word={RUNNING} />]
    : [
      <><PageLink to="transcripts" rest={["user", c.user_id]} data-reader-user={c.user_id}>{userOf(c)}</PageLink>{detail?.sponsor && ", " + sponsorIs(detail.sponsor)}</>,
      harness && c.host ? onMachine(harness, c.host) : harness || c.host,
      c.folder,
      <span title={absTime(c.first_at) + " to " + absTime(c.last_at)}>{spanWords(c.first_at, c.last_at)}</span>,
      mask,
      c.live && <LiveMark word={LIVE} />,
    ];
  return (
    <header data-reader-head>
      {sub && <BackLink label={titleOf(c)} onClick={onBack} className="-mt-2 mb-2.5 -ml-1.5" />}
      <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
        <h2 ref={title} tabIndex={-1} title={name} className="m-0 line-clamp-2 min-w-0 flex-1 basis-60 pt-0.5 text-title leading-7 font-semibold text-balance [overflow-wrap:anywhere] outline-none!" data-reader-title>{name}</h2>
        {detail && <Actions detail={detail} sessions={sessions} audit={audit} all={all} />}
      </div>
      {/* A fact brings the dot before it, left of where a line starts, and the box cuts it there. So no line starts or ends with one. */}
      <div className="-mx-1 mt-0.5 -mb-1 overflow-hidden p-1" data-reader-facts>
        <div className="-ml-5 flex flex-wrap text-dense leading-[22px] text-muted-foreground tabular-nums">
          {facts.filter(Boolean).map((f, i) => (
            <span key={i} className="min-w-0 pl-5 [overflow-wrap:anywhere]">{i > 0 && <span className="-ml-5 inline-block w-5 text-center whitespace-pre"> · </span>}{f}</span>
          ))}
        </div>
      </div>
    </header>
  );
}
