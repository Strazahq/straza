// The frame of the self-service page: a left menu like the console's, and
// the person's menu at the top right. In a window under 720 px the menu is a
// row of tabs under the header, and the console's door a button in it.
import * as React from "react";
import { ArrowUpRightIcon, ChevronDownIcon, GaugeIcon, HourglassIcon, HouseIcon, type LucideIcon, ServerIcon, SmartphoneIcon } from "lucide-react";
import { navItem } from "@/components/nav-item";
import { StrazaMark } from "@/components/straza-mark";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";
import { type SelfTab, TAB_KEYS, navigate, pathFor } from "./router";
import * as W from "./words";

const NARROW = "(max-width: 719.98px)";
const ICON: Record<SelfTab, LucideIcon> = { home: HouseIcon, approvals: HourglassIcon, servers: ServerIcon, devices: SmartphoneIcon };
const CONSOLE_PATH = "/console/";

// useWide says whether the window has room for the left menu, and follows it.
export function useWide(): boolean {
  const [narrow, setNarrow] = React.useState(() => window.matchMedia(NARROW).matches);
  React.useEffect(() => {
    const mq = window.matchMedia(NARROW);
    const on = () => setNarrow(mq.matches);
    on();
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return !narrow;
}

type Props = {
  tab: SelfTab;
  // counts is what waits on each page. A zero is not drawn.
  counts: Record<SelfTab, number>;
  wide: boolean;
  // door says the person may open the console.
  door: boolean;
  user: string;
  // onTour starts the tour, and is null where there is nothing to show.
  onTour: (() => void) | null;
  onSignOut: () => void;
  // userMenu is the button of the person's menu, which takes the focus back
  // from a tour it started.
  userMenu: React.Ref<HTMLButtonElement>;
  children: React.ReactNode;
};

// Entry is one page in the menu, or in the row of tabs. A press with a
// modifier key opens the address the way the browser does.
function Entry({ page, on, count, wide }: { page: SelfTab; on: boolean; count: number; wide: boolean }) {
  const Icon = ICON[page];
  return (
    <a
      href={pathFor(page)}
      aria-current={on ? "page" : undefined}
      className={wide
        ? navItem(on)
        : cn("flex min-h-11 shrink-0 items-center gap-1.5 px-2.5 text-dense whitespace-nowrap outline-none focus-visible:ring-2 focus-visible:ring-ring/50 focus-visible:ring-inset", on ? "font-semibold text-link shadow-[inset_0_-2px_var(--accent)]" : "text-text-2")}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
        e.preventDefault();
        navigate(page, false);
      }}
      data-nav={page}
    >
      {wide && <Icon className="size-[18px] shrink-0" aria-hidden="true" />}
      {W.TAB_LABEL[page]}
      {count > 0 && <>{" "}<span className={cn("font-mono text-caption font-normal text-warn", wide && "ml-auto rounded-pill bg-warn-bg px-[7px] leading-5")} data-count={page}>{count}</span></>}
    </a>
  );
}

export function SelfShell({ tab, counts, wide, door, user, onTour, onSignOut, userMenu, children }: Props) {
  const brand = (
    <span className="flex items-center gap-2.5 text-body font-semibold tracking-wide text-foreground">
      <StrazaMark className="size-6 shrink-0" />
      STRAZA
    </span>
  );
  const entries = TAB_KEYS.map((k) => <Entry key={k} page={k} on={k === tab} count={counts[k]} wide={wide} />);
  return (
    <div className={cn("flex min-h-screen bg-background text-foreground", wide ? "h-screen" : "flex-col")} data-self-service-app>
      {wide && (
        <aside className="flex w-[220px] shrink-0 flex-col border-r border-border bg-card" data-sidebar>
          <div className="flex h-14 shrink-0 items-center border-b border-border px-5">{brand}</div>
          <nav aria-label={W.MENU} className="flex min-h-0 flex-1 flex-col overflow-y-auto px-3 py-4">{entries}</nav>
          {door && (
            <a
              href={CONSOLE_PATH}
              className="mx-3 mb-3 flex items-center gap-2.5 rounded-md border border-border p-3 text-dense font-semibold text-foreground outline-none hover:border-link hover:bg-accent-bg focus-visible:ring-2 focus-visible:ring-ring/50"
              data-nav="console"
            >
              <GaugeIcon className="size-[18px] shrink-0" aria-hidden="true" />
              {W.CONSOLE}
              <ArrowUpRightIcon className="ml-auto size-4 shrink-0" aria-hidden="true" />
            </a>
          )}
        </aside>
      )}
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border bg-card pr-3 pl-4 min-[720px]:px-6" data-self-header>
          {!wide && brand}
          <span className="ml-auto flex min-w-0 items-center gap-1">
            {!wide && door && <Button variant="ghost" size="sm" asChild><a href={CONSOLE_PATH} data-nav="console">{W.CONSOLE} <ArrowUpRightIcon aria-hidden="true" /></a></Button>}
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button ref={userMenu} variant="ghost" size="sm" className="min-w-0 max-w-48" title={user} data-signed-in={user}><span className="truncate">{user}</span><ChevronDownIcon aria-hidden="true" /></Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-40">
                {onTour && <DropdownMenuItem onSelect={onTour}>{W.TOUR}</DropdownMenuItem>}
                <DropdownMenuItem onSelect={onSignOut}>{W.SIGN_OUT}</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </span>
        </header>
        {!wide && <nav aria-label={W.MENU} className="flex gap-0.5 overflow-x-auto border-b border-border bg-card px-2">{entries}</nav>}
        <main className={cn("min-h-0 flex-1", wide && "overflow-auto")}>{children}</main>
      </div>
    </div>
  );
}
