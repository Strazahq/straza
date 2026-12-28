// The console's side of the signed-out card: a browser sign-in with PKCE as
// OAuth client console. Sign in sends this tab to the identity provider (the
// server's own page in standalone), which sends it back to SIGNIN_PATH, where
// this card finishes the sign-in and hands the person to the page they
// started on. The session module mirrors the token per tab, so a refresh
// resumes instead of landing back here. The emergency sign-in goes to the
// server's own page, the door for the break-glass admin when the identity
// provider cannot sign anyone in.
import * as React from "react";
import { SignedOutCard } from "@/components/signed-out-card";
import { Button } from "@/components/ui/button";
import { ApiError } from "@/lib/api";
import { replaceAddress } from "@/lib/router";
import { type CheckinResponse, DOWN, SIGNIN_PATH, beginSignIn, finishSignIn, signInHost, stashProblem, takeSignInProblem } from "@/lib/session";
import type { SignedOutReason } from "@/lib/use-session";

type Phase = "idle" | "leaving" | "finishing" | "authorized";

const CONSOLE = "/console/";
const SELF_SERVICE = "/self-service/";

// FAILED words what went wrong with the last session, by the reason it is
// gone. A session that ended the way it should says nothing.
const FAILED: Partial<Record<SignedOutReason["kind"], string>> = {
  unconfirmed: "Signed out here, but Straza did not confirm the revoke. The session expires within minutes. To end it now, sign in and revoke it under Sessions.",
  unreachable: "Straza did not answer. Sign in once it is back.",
};

// landingOf is where a finished sign-in puts a person who started on back.
// An address that names no page leads an admin to the console and everybody
// else to self-service Home. A deeper one is returned to, but for a console
// page, which a person without admin standing cannot open.
function landingOf(back: string, admin: boolean): string {
  const bare = back.split("?")[0];
  if (bare === CONSOLE || bare === SELF_SERVICE) return admin ? CONSOLE : SELF_SERVICE;
  return admin || back.startsWith(SELF_SERVICE) ? back : SELF_SERVICE;
}

// SignIn is the card the console shows while the tab has no session.
// onAuthed receives the checkin response once an admin signed in. On
// SIGNIN_PATH it finishes the sign-in the identity provider answered, for
// both pages, since they share that one address.
export function SignIn({ reason, onAuthed }: { reason: SignedOutReason; onAuthed: (resp: CheckinResponse) => void }) {
  const answering = window.location.pathname === SIGNIN_PATH;
  const [phase, setPhase] = React.useState<Phase>(answering ? "finishing" : "idle");
  const [problem, setProblem] = React.useState<string | null>(() => (answering ? null : takeSignInProblem()));
  const [host, setHost] = React.useState<string | undefined>(undefined);

  React.useEffect(() => {
    let alive = true;
    signInHost().then((h) => { if (alive) setHost(h); }, () => undefined);
    return () => { alive = false; };
  }, []);

  // A Back from the identity provider can restore this page from the
  // back-forward cache with the card still leaving; say why nothing came.
  React.useEffect(() => {
    const onShow = (e: PageTransitionEvent) => {
      if (!e.persisted) return;
      setProblem(takeSignInProblem());
      setPhase("idle");
    };
    window.addEventListener("pageshow", onShow);
    return () => window.removeEventListener("pageshow", onShow);
  }, []);

  React.useEffect(() => {
    if (!answering) return undefined;
    let alive = true;
    void finishSignIn(window.location.search).then((done) => {
      if (!alive) return;
      if (!("resp" in done)) {
        if (done.back.startsWith(SELF_SERVICE)) {
          stashProblem(done.problem);
          window.location.replace(done.back);
          return;
        }
        replaceAddress(done.back);
        setProblem(done.problem);
        setPhase("idle");
        return;
      }
      // checkin already wrote the shared per-tab key, so the self-service
      // page resumes this same session.
      const to = landingOf(done.back, !!done.resp.admin_grants || !!done.resp.admin_servers);
      if (to.startsWith(SELF_SERVICE)) {
        window.location.replace(to);
        return;
      }
      setPhase("authorized");
      replaceAddress(to);
      onAuthed(done.resp);
    });
    return () => { alive = false; };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const start = async (emergency = false) => {
    setPhase("leaving");
    setProblem(null);
    try {
      // The query goes along, because a period of the Overview stands in it.
      await beginSignIn({ emergency, back: window.location.pathname + window.location.search });
    } catch (e) {
      setProblem(e instanceof ApiError && e.unreachable ? DOWN : e instanceof Error ? e.message : String(e));
      setPhase("idle");
    }
  };

  const idle = phase === "idle";
  const said = idle && (problem || FAILED[reason.kind]);
  return (
    <SignedOutCard notice={said ? { tone: "warn", text: said } : null} busy={!idle} onSignIn={() => void start()}>
      {/* With no identity provider, Sign in already opens Straza's own page, where the emergency sign-in goes too. */}
      {idle && host !== "" && (
        <Button variant="link" size="sm" className="-mt-3 self-center text-caption text-muted-foreground" onClick={() => void start(true)} title="For the break-glass admin when the identity provider is down.">
          Emergency sign-in
        </Button>
      )}
    </SignedOutCard>
  );
}
