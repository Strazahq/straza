// The whole page while nobody is signed in, on the console and on the
// self-service page alike: the logo and one button. What failed stands above
// the card, and a page may put its own second door under the button.
import type * as React from "react";
import { LoaderCircleIcon } from "lucide-react";
import { StrazaMark } from "@/components/straza-mark";
import { Button } from "@/components/ui/button";

// NoticeTone is the edge of a notice.
export type NoticeTone = "ok" | "warn" | "danger" | "unknown";
const EDGE: Record<NoticeTone, string> = { ok: "border-l-ok", warn: "border-l-warn", danger: "border-l-danger", unknown: "border-l-unknown" };
export const noticeEdge = (tone: NoticeTone) => "rounded-md border border-border border-l-[3px] bg-card text-dense text-text-2 " + EDGE[tone];

type Props = {
  notice: { tone: NoticeTone; text: string } | null;
  // busy says that a sign-in is on its way out or back, so a press would
  // start a second one.
  busy?: boolean;
  onSignIn: () => void;
  children?: React.ReactNode;
};

export function SignedOutCard({ notice, busy = false, onSignIn, children }: Props) {
  return (
    <main className="flex min-h-screen flex-col items-center justify-center gap-4 p-6 text-foreground" data-signed-out>
      {notice && (
        <p className={"m-0 w-[360px] max-w-full px-3 py-2.5 leading-relaxed " + noticeEdge(notice.tone)} role="status" data-notice={notice.tone}>{notice.text}</p>
      )}
      <div className="flex w-[360px] max-w-full flex-col gap-6 rounded-md border border-border bg-card px-8 pt-9 pb-8" aria-busy={busy || undefined} data-sign-in-card>
        <h1 className="m-0 flex items-center justify-center gap-3 text-title leading-9 font-semibold">
          <StrazaMark full className="size-9 shrink-0" />
          Straza
        </h1>
        <Button size="lg" className="w-full text-body" disabled={busy} onClick={onSignIn} data-sign-in>
          {busy && <LoaderCircleIcon className="animate-spin" aria-hidden="true" />}
          Sign in
        </Button>
        {children}
      </div>
    </main>
  );
}
