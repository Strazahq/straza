// What the tour shows a person, and whether this browser has seen it. The
// steps follow what the menu holds for the person: an account that may not
// approve gets no step about approving, and the console has a step only where
// its door stands in the menu.
import type { Standing } from "./context";
import type { SelfTab } from "./router";
import * as W from "./words";

export type TourStep = { key: SelfTab | "console"; title: string; text: string };

export function tourStepsOf(standing: Standing, console: boolean): TourStep[] {
  // What the account may do is not known yet, so no step can be left out.
  if (standing.kind !== "read") return [];
  const approves = standing.browser || standing.mobile;
  const keys = (["approvals", "servers", "devices"] as const).filter((k) => approves || k === "servers");
  const steps: TourStep[] = keys.map((key) => ({ key, title: W.TAB_LABEL[key], text: W.TOUR_SAYS[key] }));
  if (console) steps.push({ key: "console", title: W.CONSOLE, text: W.TOUR_SAYS.console });
  // One entry needs no tour.
  return steps.length > 1 ? steps : [];
}

// KEY marks a browser whose reader skipped or finished the tour. It names
// nobody, because the offer is made once to a browser.
const KEY = "straza.self-service.tour";

export function tourSeen(): boolean {
  try {
    return window.localStorage.getItem(KEY) !== null;
  } catch {
    return false;
  }
}

export function rememberTour(): void {
  try {
    window.localStorage.setItem(KEY, "seen");
  } catch {
    // A private window has no storage, and the offer then rests until the
    // next load.
  }
}
