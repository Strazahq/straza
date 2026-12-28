import * as React from "react";
import { ArrowLeftIcon, ChevronDownIcon, RefreshCwIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { Chip } from "@/components/chip";
import { KindIcon } from "@/components/kind-icon";
import type { CaptureConfig } from "@/lib/api";
import { canHash, sha256Hex } from "@/lib/chain";
import { isPlainClick, navigate, pathFor } from "@/lib/router";
import { landing, routeByKey } from "@/lib/routes";
import { cutID, userKindOf } from "@/lib/session-words";
import {
  AGENTS_AND_PEOPLE, EXACT_FIELD, FIND_EXACT, MORE, OPEN, OPEN_BY_ID, OPEN_USER, RELOAD, SEARCH, SESSION_ID, TYPE_ID, recordingWord, whoLine,
} from "@/lib/transcript-list-words";
import { EXACT_HINT, EXACT_NEEDS_SECURE, TYPE_WHAT, captureLine } from "@/lib/transcript-words";
import { cn } from "@/lib/utils";

const route = routeByKey("transcripts");

// Capture is the recording part of the server's settings as it was read.
export type Capture = { config: CaptureConfig | null; failed: boolean };

// ListsHead is the head of the Transcripts screen in one line, over the
// lists and over the reader: where the page is, whether recording is on, and
// the two ways in that need no list.
export function ListsHead({ capture, onReload, onExact, onSession }: { capture: Capture; onReload: () => void; onExact: () => void; onSession: () => void }) {
  const posture = captureLine(capture.config, capture.failed);
  return (
    <div className="flex h-12 shrink-0 items-center border-b border-border bg-background pr-3 pl-5" data-page-head>
      <nav aria-label="Breadcrumb" className="pt-[3px] text-muted-foreground">
        <a href={pathFor(landing.key)} className="underline-offset-4 hover:text-foreground hover:underline" onClick={(e) => { if (isPlainClick(e)) { e.preventDefault(); navigate(landing.key); } }}>Straza</a>
        <span aria-hidden="true" className="mx-2">/</span>
      </nav>
      <h1 tabIndex={-1} className="mr-3 rounded-md text-title leading-7 font-semibold">{route.label}</h1>
      {(capture.config || capture.failed) && (
        <Tooltip>
          <TooltipTrigger asChild>
            <span tabIndex={0} className="inline-flex rounded-md" data-recording>
              <Chip tone={posture.tone} className={cn("gap-[5px] font-sans", posture.tone !== "plain" && "border-transparent")}>
                <span className="size-[7px] rounded-pill bg-current" aria-hidden="true" />{recordingWord(posture.word)}
              </Chip>
            </span>
          </TooltipTrigger>
          <TooltipContent className="max-w-[52ch] leading-snug">{posture.text}</TooltipContent>
        </Tooltip>
      )}
      <div className="ml-auto flex items-center gap-1">
        <Button variant="ghost" size="sm" className="font-normal" onClick={onReload}><RefreshCwIcon />{RELOAD}</Button>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="sm" className="font-normal">{MORE}<ChevronDownIcon className="size-3.5" /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="border-border bg-background dark:bg-secondary">
            <DropdownMenuItem onSelect={onExact} className="h-8 cursor-pointer rounded-md focus:bg-pill">{FIND_EXACT}</DropdownMenuItem>
            <DropdownMenuItem onSelect={onSession} className="h-8 cursor-pointer rounded-md focus:bg-pill">{OPEN_BY_ID}</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </div>
  );
}

// ExactDialog hashes the typed value here and hands on its hash alone, so
// the value never leaves this browser and stays nowhere on the page.
export function ExactDialog({ onFind, onClose }: { onFind: (hash: string) => void; onClose: () => void }) {
  const [miss, setMiss] = React.useState(false);
  const box = React.useRef<HTMLTextAreaElement>(null);
  const find = async () => {
    const value = box.current?.value.trim() || "";
    if (!value) { setMiss(true); box.current?.focus(); return; }
    onFind("sha256:" + (await sha256Hex(value)));
  };
  return (
    <Dialog open onOpenChange={(o) => { if (!o) onClose(); }}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{FIND_EXACT}</DialogTitle>
          <DialogDescription>{canHash ? EXACT_HINT : EXACT_NEEDS_SECURE}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="exact-value">{EXACT_FIELD}</Label>
          <Textarea id="exact-value" ref={box} disabled={!canHash} autoComplete="off" spellCheck={false} aria-invalid={miss || undefined} aria-describedby={miss ? "exact-miss" : undefined} onChange={() => setMiss(false)} className="max-h-60" />
          {miss && <p id="exact-miss" className="text-caption text-danger">{TYPE_WHAT}</p>}
        </div>
        <DialogFooter><Button disabled={!canHash} onClick={() => void find()}>{SEARCH}</Button></DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// SessionDialog opens the conversation of a session by the session's id, as
// it stands in an audit record or in a log.
export function SessionDialog({ onOpen, onClose }: { onOpen: (id: string) => void; onClose: () => void }) {
  const [id, setID] = React.useState("");
  const [miss, setMiss] = React.useState(false);
  return (
    <Dialog open onOpenChange={(o) => { if (!o) onClose(); }}>
      <DialogContent aria-describedby={undefined}>
        <DialogHeader><DialogTitle>{OPEN_BY_ID}</DialogTitle></DialogHeader>
        <form className="flex flex-col gap-4" onSubmit={(e) => { e.preventDefault(); if (id.trim()) onOpen(id.trim()); else setMiss(true); }}>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="open-session-id">{SESSION_ID}</Label>
            <Input id="open-session-id" value={id} onChange={(e) => { setID(e.target.value); setMiss(false); }} autoComplete="off" spellCheck={false} aria-invalid={miss || undefined} aria-describedby={miss ? "session-miss" : undefined} className="font-mono" />
            {miss && <p id="session-miss" className="text-caption text-danger">{TYPE_ID}</p>}
          </div>
          <DialogFooter><Button type="submit">{OPEN}</Button></DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// Facts say who the user of a page is, as a list or their own row told it.
export type Facts = { username?: string; kind?: string; sponsor?: string; swarm?: string };

// PersonHead is the top of one user's page: the way back, who it is, and the
// door to the user itself for a role that may read users.
export function PersonHead({ id, facts, identity, onBack }: { id: string; facts: Facts | null; identity: boolean; onBack: () => void }) {
  const kind = userKindOf(facts?.kind);
  return (
    <div className="pt-3.5" data-person={id}>
      <button type="button" onClick={onBack} className="mb-1.5 -ml-1.5 flex h-7 cursor-pointer items-center gap-1.5 rounded-md px-1.5 text-link hover:bg-pill"><ArrowLeftIcon className="size-4" aria-hidden="true" />{AGENTS_AND_PEOPLE}</button>
      <div className="flex min-h-8 items-center gap-4">
        <h2 className="flex min-w-0 flex-1 items-center gap-2.5 text-title leading-7 font-semibold">
          {kind && <KindIcon kind={kind} className={cn("size-5 shrink-0", kind === "agent" ? "text-teal" : "text-muted-foreground")} />}
          <span className="truncate" title={facts?.username || id}>{facts ? facts.username || cutID(id) : ""}</span>
        </h2>
        {identity && <Button variant="outline" size="sm" className="font-normal" onClick={() => navigate("users", [id])}>{OPEN_USER}</Button>}
      </div>
      <p className="min-h-[22px] leading-[22px] text-muted-foreground" data-who-line>
        {whoLine(facts || {}).map((part, i) => <React.Fragment key={part}>{i > 0 && <span aria-hidden="true" className="mx-2">·</span>}<span>{part}</span></React.Fragment>)}
      </p>
    </div>
  );
}
