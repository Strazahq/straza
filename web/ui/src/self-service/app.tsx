// The self-service page: four pages in the address, Home, Approvals, MCP
// servers and Devices, each opened by a head of its own, inside the frame of
// shell.tsx. All of it is for a signed-in person. Without a session, or while
// one resumes, the page is one card with Sign in, and everything the pages
// held is unmounted. The login session, shared per tab with the console, says
// who the person is, and the set-up device, kept in IndexedDB, signs their
// decisions. Straza takes the device only beside a session of the person who
// set it up.
import * as React from "react";
import { PlusIcon, XIcon } from "lucide-react";
import { SignedOutCard, noticeEdge } from "@/components/signed-out-card";
import { Button } from "@/components/ui/button";
import { Toaster } from "@/components/ui/sonner";
import { TooltipProvider } from "@/components/ui/tooltip";
import { ScreenBoundary } from "@/components/screen-boundary";
import { type ApiError, type ApprovalRow, type SelfAnswer, readSelf, selfEnrollToken, selfRequests, selfServers } from "@/lib/api";
import { DEVICE_POLL_MS } from "@/lib/approval-model";
import { notify } from "@/lib/notify";
import { DOWN, beginSignIn, takeSignInProblem } from "@/lib/session";
import { type SessionState, useSession } from "@/lib/use-session";
import { useTheme } from "@/lib/theme";
import { useTimeZone } from "@/lib/timezone";
import { bindDevice, boundDevice, pending } from "./approver-api";
import { takeComeBack } from "./come-back";
import { type Notice, SelfContext, type SelfState, deviceWork, standingOf } from "./context";
import { type CredentialRow, needing } from "./credential-rows";
import { teardown as pushTeardown } from "./push";
import { navigate, useSelfRoute } from "./router";
import { type ApproverRow, toSelfRow } from "./rows";
import { useDevices } from "./self-devices";
import { SelfShell, useWide } from "./shell";
import { signMessageB64 } from "./sign";
import { type Enrollment, type StorageOutlook, loadEnrollment, patchEnrollment, storageAvailable, storageOutlook, storedToken, wipeEnrollment } from "./store";
import { rememberTour, tourSeen, tourStepsOf } from "./tour-steps";
import * as W from "./words";

const HomeTab = React.lazy(() => import("./home-tab").then((m) => ({ default: m.HomeTab })));
const RequestsTab = React.lazy(() => import("./requests-tab").then((m) => ({ default: m.RequestsTab })));
const CredentialsTab = React.lazy(() => import("./credentials-tab").then((m) => ({ default: m.CredentialsTab })));
const DevicesTab = React.lazy(() => import("./devices-tab").then((m) => ({ default: m.DevicesTab })));
const TourOffer = React.lazy(() => import("./tour").then((m) => ({ default: m.TourOffer })));
const TourSteps = React.lazy(() => import("./tour").then((m) => ({ default: m.TourSteps })));
const SetupDialog = React.lazy(() => import("./setup-dialog").then((m) => ({ default: m.SetupDialog })));
const EnrollSheet = React.lazy(() => import("@/components/approver-enroll-sheet").then((m) => ({ default: m.EnrollSheet })));

// BOOT_STORAGE_MS bounds the storage reads at boot and the token read before
// each approver call: an IndexedDB open jammed by another tab must not strand
// the page.
const BOOT_STORAGE_MS = 3000;
// COUNT_MS is how often the shell reads what waits for the menu's count on a
// page without the queue, which asks more often itself.
const COUNT_MS = 15000;

function bounded<T>(p: Promise<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error("it did not answer within 3 seconds")), BOOT_STORAGE_MS);
    p.then((v) => { clearTimeout(t); resolve(v); }, (e) => { clearTimeout(t); reject(e); });
  });
}

// sayable is a sign-in sentence as this page shows it. DOWN, the session
// module's sentence for a sign-in that could not reach Straza, asks the
// reader to check that Straza runs, so the page shows its own in its place.
function sayable(text: string): string {
  return text === DOWN ? W.NO_ANSWER : text;
}

type Sheets = SelfState["sheets"];

// SelfServiceApp is the page: the signed-out card, or the pages of the
// signed-in person. The notice stands here, because Sign out and a sign-in
// that failed are said on the card.
export function SelfServiceApp() {
  const { state, signedIn, signOut } = useSession({ adminOnly: false });
  const [notice, setNotice] = React.useState<Notice | null>(null);
  const isIn = state.kind === "signed-in";
  React.useEffect(() => { if (!isIn) document.title = W.BRAND; }, [isIn]);

  // Sign in sends this tab to the identity provider and back to the address
  // the person is on. A failure to leave shows as the page's notice.
  const openSignIn = () => {
    beginSignIn({ back: window.location.pathname }).catch((e: unknown) => {
      const text = (e as { unreachable?: boolean }).unreachable ? W.NO_ANSWER : e instanceof Error ? e.message : String(e);
      setNotice({ tone: "warn", text: sayable(text), signedOut: true });
    });
  };
  // A sign-in that failed after the identity provider, or came back without
  // an answer, says why once on arrival.
  React.useEffect(() => {
    const say = () => {
      const problem = takeSignInProblem();
      if (problem) setNotice({ tone: "warn", text: sayable(problem), signedOut: true });
    };
    say();
    // A Back from the identity provider can restore this page from the
    // back-forward cache, which runs no effect, so the restore asks again.
    const onShow = (e: PageTransitionEvent) => { if (e.persisted) say(); };
    window.addEventListener("pageshow", onShow);
    return () => window.removeEventListener("pageshow", onShow);
  }, []);
  // A provider's answer that comes back to a signed-out tab is dropped from
  // the address, and a sign-in that is lost with it is said. The words of a
  // refusal come from the address, so they are not repeated beside Sign in.
  React.useEffect(() => {
    if (state.kind !== "signed-out") return;
    const came = takeComeBack();
    if (came && "code" in came) setNotice({ tone: "warn", text: W.CAME_BACK_SIGNED_OUT, signedOut: true });
  }, [state.kind]);

  const onSignOut = () => {
    setNotice({ tone: "ok", text: W.SIGNED_OUT, signedOut: true });
    return signOut();
  };

  if (state.kind !== "signed-in") return <SignedOutCard notice={notice && notice.signedOut ? notice : null} onSignIn={openSignIn} />;
  return <SignedInPage session={state} signedIn={signedIn} onSignOut={onSignOut} notice={notice} setNotice={setNotice} />;
}

type PageProps = {
  session: Extract<SessionState, { kind: "signed-in" }>;
  signedIn: SelfState["signedIn"];
  onSignOut: () => Promise<void>;
  notice: Notice | null;
  setNotice: (n: Notice | null) => void;
};

// SignedInPage is the frame, the pages and the dialogs of one signed-in
// person. It lives as long as the session, so its end drops every row, count
// and open request, and unbinds the device.
function SignedInPage({ session, signedIn, onSignOut, notice, setNotice }: PageProps) {
  const tab = useSelfRoute();
  const { resolved } = useTheme();
  useTimeZone();

  const [self, setSelf] = React.useState<SelfAnswer | null | "error">(null);
  // record is this browser as it is set up, and one that waits to be allowed
  // is no enrollment yet to the pages. others says that Straza answered it is
  // another person's, and the pages then take the browser as not set up.
  const [record, setRecord] = React.useState<Enrollment | null>(null);
  const [others, setOthers] = React.useState(false);
  const pendingHere = !others && record && record.pendingUntil ? record : null;
  const enrollment = !others && record && !record.pendingUntil ? record : null;
  const othersHere = others ? record : null;
  const [booted, setBooted] = React.useState(false);
  const [storage, setStorage] = React.useState<{ usable: boolean; outlook: StorageOutlook }>({ usable: true, outlook: "unknown" });
  const [sheets, setSheets] = React.useState<Sheets>({ enable: false, phone: false });
  // live is false once the session is over, so that a read or a setup that
  // ends after it binds no device.
  const live = React.useRef(true);
  const setupOpen = React.useRef(false);
  setupOpen.current = sheets.enable;
  // drawn says a sheet was opened once, so its code loads on the first
  // press and stays mounted for its closing animation.
  const [drawn, setDrawn] = React.useState<Sheets>({ enable: false, phone: false });
  const [waiting, setWaiting] = React.useState<ApprovalRow[] | null | "error">(null);
  const [servers, setServers] = React.useState<CredentialRow[] | null | "error">(null);
  const [serverReads, setServerReads] = React.useState(0);

  // bind puts a record into the approver lane with the three callbacks the
  // refresh and revoke doctrine needs: this device's stored token is read
  // back, a refreshed token is patched into the record, and a revoked device
  // tears down its push route, wipes the record and tells the person in red.
  // While the setup dialog shows a browser that waits, the dialog says why it
  // stopped waiting. onOtherUser marks the browser as another person's until
  // the session ends or the browser is removed.
  const bind = React.useCallback((rec: Enrollment) => {
    if (!live.current) return;
    bindDevice({
      id: rec.deviceId,
      token: rec.deviceToken,
      sign: (message) => signMessageB64(rec.keys.privateKey, message),
      stored: () => bounded(storedToken(rec.deviceId)),
      onToken: async (token, expiresIn) => {
        rec.deviceToken = token;
        rec.tokenExpiresAt = Date.now() + expiresIn * 1000;
        await patchEnrollment({ deviceToken: token, tokenExpiresAt: rec.tokenExpiresAt });
      },
      onRevoked: async () => {
        // A call that was on its way when the person removed this browser
        // hears about it last, and the record is gone already.
        if (boundDevice()?.id !== rec.deviceId) return;
        await pushTeardown();
        await wipeEnrollment();
        bindDevice(null);
        setRecord(null);
        if (!rec.pendingUntil || !setupOpen.current) setNotice({ tone: "danger", text: W.REVOKED });
      },
      onOtherUser: () => { if (boundDevice()?.id === rec.deviceId) setOthers(true); },
    });
  }, [setNotice]);

  const setEnrollment = React.useCallback((rec: Enrollment | null) => {
    if (rec) bind(rec);
    else bindDevice(null);
    setOthers(false);
    setRecord(rec);
  }, [bind]);

  // takeStored reads the stored record and asks Straza whose browser it is,
  // with the one read that hands out no challenge, before the pages hear of
  // it. It answers whether a record stands. A record Straza no longer knows
  // is wiped on the way, and an answer that does not come leaves the record
  // as the person's own, which the pages' next read corrects.
  const takeStored = React.useCallback(async (): Promise<boolean> => {
    const rec = await bounded(loadEnrollment());
    if (!rec) return false;
    setOthers(false);
    bind(rec);
    await bounded(pending("mine")).catch(() => undefined);
    if (boundDevice()?.id !== rec.deviceId) return false;
    setRecord(rec);
    return true;
  }, [bind]);

  // While this browser waits to be allowed, the queue's own read says when a
  // phone allowed it: it answers 403 until then and 200 after. A denied or a
  // removed browser answers device_revoked, which onRevoked takes, and any
  // other answer says nothing about the wait. The person's clock is not
  // asked, because strazad ends the wait by its own.
  const waitingRef = React.useRef(pendingHere);
  waitingRef.current = pendingHere;
  const waitingID = pendingHere ? pendingHere.deviceId : "";
  React.useEffect(() => {
    if (!waitingID) return undefined;
    let alive = true;
    let busy = false;
    const ask = async () => {
      if (busy) return;
      busy = true;
      const allowed = await pending("decidable").then(() => true, () => false);
      busy = false;
      const rec = waitingRef.current;
      if (!alive || !allowed || !rec) return;
      void patchEnrollment({ pendingUntil: undefined }).catch(() => undefined);
      setEnrollment({ ...rec, pendingUntil: undefined });
      notify.ok(W.setUpToast((rec.user && rec.user.username) || ""));
    };
    void ask();
    const t = setInterval(() => void ask(), DEVICE_POLL_MS);
    return () => { alive = false; clearInterval(t); };
  }, [waitingID, setEnrollment]);

  // Boot: the storage outlook and the stored enrolment, each bounded. The
  // tabs are drawn after it, so none of them reads as a browser it is not.
  React.useEffect(() => {
    let alive = true;
    live.current = true;
    (async () => {
      const usable = storageAvailable();
      let outlook: StorageOutlook = "unknown";
      let broken = "";
      if (usable) {
        outlook = await bounded(storageOutlook()).catch(() => "unknown" as StorageOutlook);
        try {
          await takeStored();
        } catch (e) {
          broken = e instanceof Error ? e.message : String(e);
        }
      }
      if (!alive) return;
      setStorage({ usable: usable && !broken, outlook });
      if (broken) setNotice({ tone: "danger", text: W.STORAGE_BROKEN(broken) });
      setBooted(true);
    })();
    return () => { alive = false; live.current = false; bindDevice(null); };
  }, [takeStored, setNotice]);

  // The /v1/self read follows the session: who this is and what the account
  // may set up, computed by the same server code that gates the mint.
  const refreshSelf = React.useCallback(async () => {
    try {
      setSelf(await readSelf());
    } catch (e) {
      if ((e as ApiError).status === 401) setSelf(null);
      else setSelf("error");
    }
  }, []);
  React.useEffect(() => { void refreshSelf(); }, [refreshSelf]);

  // The credentials that the MCP servers count and Home read: the person's
  // rows, then each sponsored agent's, one call after another as the MCP
  // servers page reads them. It runs once the person and their agents are
  // known. The rows of that page follow every act on it, so once it handed
  // over its own, an answer that is still out here is dropped.
  const selfRead = self !== null;
  const handed = React.useRef(0);
  const takeServers = React.useCallback((rows: CredentialRow[]) => { handed.current++; setServers(rows); }, []);
  const sponsoredKey = self && self !== "error" ? (self.sponsored || []).join(",") : "";
  React.useEffect(() => {
    if (!selfRead) {
      setServers(null);
      return undefined;
    }
    let alive = true;
    const before = handed.current;
    const names = sponsoredKey ? sponsoredKey.split(",") : [];
    void (async () => {
      try {
        const got: CredentialRow[] = ((await selfServers("")) || []).map((r) => ({ ...r, who: "", read: Date.now() }));
        for (const u of names) got.push(...((await selfServers(u)) || []).map((r) => ({ ...r, who: u, read: Date.now() })));
        if (alive && handed.current === before) setServers(got);
      } catch (e) {
        // A 401 has already ended the session inside the api module, so the
        // page redraws as signed out and says nothing here.
        if (alive && handed.current === before && (e as ApiError).status !== 401) setServers("error");
      }
    })();
    return () => { alive = false; };
  }, [selfRead, sponsoredKey, serverReads]);
  const readServers = React.useCallback(() => setServerReads((n) => n + 1), []);

  // The devices are read once this browser knows its own record, and again
  // when something may have changed them: another page, this browser's record,
  // and the Add a phone sheet, which a phone may have paired from by the time
  // it closes.
  const devices = useDevices(booted, [tab, record?.deviceId, sheets.phone].join("|"));

  // The waiting requests belong to one lane, the device or the sign-in, so
  // a change of it drops them until the queue reads again.
  const lane = enrollment ? enrollment.deviceId : "";
  React.useEffect(() => { setWaiting(null); }, [lane]);

  // Home and Approvals hold the queue, which reads what waits. On the other
  // pages the shell reads it for the menu's count, with the sign-in session,
  // which hands out no challenge, so nothing is signed from these rows.
  const queued = tab === "home" || tab === "approvals";
  React.useEffect(() => {
    if (!booted || queued) return undefined;
    let alive = true;
    const read = () => {
      if (document.visibilityState === "hidden") return;
      selfRequests<ApproverRow>("decidable").then(
        (a) => { if (alive) setWaiting((a.requests || []).map(toSelfRow).filter((r) => r.state === "pending")); },
        // A 401 has already ended the session, and any other failure leaves
        // no count that could be trusted.
        (e: ApiError) => { if (alive) setWaiting(e.status === 401 ? null : "error"); },
      );
    };
    read();
    const t = setInterval(read, COUNT_MS);
    return () => { alive = false; clearInterval(t); };
  }, [booted, queued, lane]);

  // opener is the element that had the focus when the setup dialog opened,
  // which takes the focus back when the dialog closes.
  const opener = React.useRef<HTMLElement | null>(null);
  const othersRef = React.useRef(others);
  othersRef.current = others;
  const setSheet = React.useCallback((which: keyof Sheets, open: boolean) => {
    // A record of another person stays until it is removed.
    if (open && which === "enable" && othersRef.current) return;
    if (open && which === "enable") {
      const el = document.activeElement;
      opener.current = el instanceof HTMLElement && el !== document.body ? el : null;
    }
    if (open) setDrawn((s) => (s[which] ? s : { ...s, [which]: true }));
    setSheets((s) => (s[which] === open ? s : { ...s, [which]: open }));
  }, []);
  // Add a phone is the console's sheet over the person's own mint; the
  // phone then approves the requests routed to them, this page aside.
  const me = session.user || (self && self !== "error" ? self.username : "");
  const phone = React.useMemo(() => ({
    username: me,
    mint: async () => {
      const a = await selfEnrollToken("mobile");
      return { ...a, servers: a.servers || [], user: { id: (a.user && a.user.id) || "", username: (a.user && a.user.username) || me } };
    },
  }), [me]);

  const value: SelfState = {
    session,
    self,
    refreshSelf,
    enrollment,
    pendingHere,
    othersHere,
    setEnrollment,
    takeStored,
    storage,
    signedIn,
    notice,
    setNotice,
    sheets,
    setSheet,
    devices,
    waiting,
    setWaiting,
    servers,
    readServers,
    setServers: takeServers,
  };

  // The tour offers itself on Home while nothing waits for an answer, until
  // this browser's reader skipped or finished one. A request that arrives
  // while it runs ends it, since the tour would dim it, and the offer comes
  // back once nothing waits. known is the requests that waited when it
  // started. A list that was not read by then counts as empty.
  const wide = useWide();
  const door = !!session.grants || session.servers > 0;
  const steps = tourStepsOf(standingOf({ self }), door && wide);
  const [offer, setOffer] = React.useState(() => !tourSeen());
  const [touring, setTouring] = React.useState(false);
  const known = React.useRef<Set<string>>(new Set());
  const userMenu = React.useRef<HTMLButtonElement>(null);
  const tourOpener = React.useRef<HTMLElement | null>(null);
  const startTour = (from: HTMLElement | null) => {
    tourOpener.current = from;
    known.current = new Set(Array.isArray(waiting) ? waiting.map((r) => r.id) : []);
    setTouring(true);
    // Home reads the requests, so one that arrives is heard of there.
    navigate("home", false);
  };
  const endTour = () => {
    rememberTour();
    setOffer(false);
    setTouring(false);
  };
  React.useEffect(() => {
    if (!touring || !Array.isArray(waiting)) return;
    if (waiting.some((r) => !known.current.has(r.id))) setTouring(false);
  }, [touring, waiting]);
  const offers = offer && !touring && booted && tab === "home" && Array.isArray(waiting) && waiting.length === 0 && steps.length > 0;

  // A page's head takes focus when the person moves to another page, so a
  // screen reader starts at the new title, unless a tour holds the focus.
  // The move waits until the press that opened the page is over.
  const head = React.useRef<HTMLHeadingElement>(null);
  const shown = React.useRef(tab);
  const touringRef = React.useRef(touring);
  touringRef.current = touring;
  React.useEffect(() => {
    document.title = W.docTitle(tab);
    if (shown.current === tab) return undefined;
    shown.current = tab;
    const t = setTimeout(() => { if (!touringRef.current) head.current?.focus(); }, 0);
    return () => clearTimeout(t);
  }, [tab]);

  // toOpener gives the focus back to what opened the setup dialog, however
  // it closed. A setup that landed took its button away, and a request dialog
  // closed itself to open this one, so the page's title takes the focus when
  // the opener is gone.
  const toOpener = React.useCallback((e: Event) => {
    e.preventDefault();
    const el = opener.current;
    opener.current = null;
    (el && el.isConnected ? el : head.current)?.focus();
  }, []);

  const afterTour = React.useCallback((e: Event) => {
    e.preventDefault();
    const el = tourOpener.current;
    (el && el.isConnected ? el : head.current)?.focus();
  }, []);

  // A person with nothing to approve with finds Add a phone in the one row of
  // Devices, so the head leaves it out, also while it is not known yet.
  const standing = standingOf({ self });
  const work = deviceWork({ self, enrollment, pendingHere, devices });
  const bare = work === "reading" || (work === "missing" && !devices.list?.length);
  const action = tab === "devices" && standing.kind === "read" && standing.mobile && !bare
    ? <Button variant="outline" size="sm" onClick={() => setSheet("phone", true)} data-add-phone><PlusIcon /> {W.ADD_PHONE}</Button>
    : null;

  // counts is what waits for the person on each page. Home counts what it
  // shows, and Devices carries none, since a missing device is no count of
  // devices.
  const approvals = Array.isArray(waiting) ? waiting.length : 0;
  const problems = Array.isArray(servers) ? needing(servers).length : 0;
  const counts = { home: approvals + problems + (work === "missing" || work === "waiting" ? 1 : 0), approvals, servers: problems, devices: 0 };

  const opening = <p className="m-0 text-dense text-muted-foreground">{W.OPENING}</p>;

  return (
    <SelfContext.Provider value={value}>
      <TooltipProvider delayDuration={200}>
        <SelfShell tab={tab} counts={counts} wide={wide} door={door} user={session.user} onTour={steps.length > 0 ? () => startTour(userMenu.current) : null} onSignOut={() => void onSignOut()} userMenu={userMenu}>
          {/* The dialogs draw over the page, so what is seen here is why one could not load. */}
          <React.Suspense fallback={null}>
            <ScreenBoundary>
              {drawn.enable && <SetupDialog open={sheets.enable} onOpenChange={(o) => setSheet("enable", o)} onCloseAutoFocus={toOpener} />}
              {drawn.phone && <EnrollSheet open={sheets.phone} onOpenChange={(o) => setSheet("phone", o)} self={phone} phonePaste={W.PHONE_PASTE} />}
            </ScreenBoundary>
          </React.Suspense>
          {/* The tour loads on its own, so its arrival never hides an open dialog. */}
          <React.Suspense fallback={null}>
            <ScreenBoundary>
              {offers && <TourOffer steps={steps.length} onSkip={endTour} onStart={() => startTour(null)} />}
              {touring && steps.length > 0 && <TourSteps steps={steps} wide={wide} onEnd={endTour} onCloseAutoFocus={afterTour} />}
            </ScreenBoundary>
          </React.Suspense>
          <div className="flex flex-col gap-7 px-4 pt-5 pb-32 min-[720px]:px-8 min-[720px]:pt-7">
            {notice && (
              <div className={"flex items-start gap-2 py-1 pr-1 pl-3 " + noticeEdge(notice.tone)} role="status" data-notice={notice.tone}>
                <p className="m-0 min-w-0 flex-1 py-1.5">{notice.text}</p>
                <Button variant="ghost" size="icon-sm" aria-label={W.DISMISS} onClick={() => setNotice(null)}><XIcon /></Button>
              </div>
            )}
            <div className="flex min-h-8 flex-wrap items-center gap-3" data-tab-head={tab}>
              <h1 ref={head} tabIndex={-1} className="m-0 min-w-0 flex-1 text-title leading-7 font-semibold text-foreground outline-none">{W.TAB_LABEL[tab]}</h1>
              {action}
            </div>
            {booted ? (
              <React.Suspense fallback={opening}>
                <ScreenBoundary key={tab}>
                  {tab === "home" ? <HomeTab /> : tab === "approvals" ? <RequestsTab /> : tab === "servers" ? <CredentialsTab /> : <DevicesTab />}
                </ScreenBoundary>
              </React.Suspense>
            ) : opening}
          </div>
        </SelfShell>
        <Toaster theme={resolved} closeButton />
      </TooltipProvider>
    </SelfContext.Provider>
  );
}
