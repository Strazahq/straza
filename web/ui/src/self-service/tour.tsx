// The tour of the self-service page: the offer in the corner of Home, and
// the steps, each of which points at one entry of the menu and dims the rest.
// A step is a modal dialog, so the focus stays inside it, Escape skips it and
// a screen reader hears it. Nothing about it moves when the person asked for
// less motion.
import * as React from "react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { Button } from "@/components/ui/button";
import type { TourStep } from "./tour-steps";
import * as W from "./words";

const CARD = "fixed z-50 grid gap-3 rounded-md border border-border bg-popover p-4 text-popover-foreground shadow-lg outline-none";
const LINE = "flex items-center gap-2";
const PLACE = "mr-auto text-dense text-muted-foreground";

// TourOffer asks once, in the lower right corner, and takes no focus.
export function TourOffer({ steps, onSkip, onStart }: { steps: number; onSkip: () => void; onStart: () => void }) {
  return (
    <section className={CARD + " inset-x-4 bottom-4 min-[720px]:left-auto min-[720px]:right-6 min-[720px]:bottom-6 min-[720px]:w-[300px]"} aria-labelledby="tour-ask" data-tour-offer>
      <h2 id="tour-ask" className="m-0 text-read font-semibold">{W.TOUR_ASK}</h2>
      <div className={LINE}>
        <span className={PLACE}>{W.tourSteps(steps)}</span>
        <Button variant="ghost" size="sm" onClick={onSkip}>{W.SKIP}</Button>
        <Button size="sm" onClick={onStart}>{W.START}</Button>
      </div>
    </section>
  );
}

type Box = { left: number; top: number; right: number; bottom: number };

// entryOf finds the menu entry a step points at.
const entryOf = (key: TourStep["key"]) => document.querySelector<HTMLElement>('[data-nav="' + key + '"]');

// useBox is where the entry of a step stands, followed while the window
// changes under it. A tab row that is wider than a phone scrolls to it first.
function useBox(key: TourStep["key"]): Box | null {
  const [box, setBox] = React.useState<Box | null>(null);
  React.useLayoutEffect(() => {
    entryOf(key)?.scrollIntoView({ block: "nearest", inline: "center" });
    const measure = () => {
      const r = entryOf(key)?.getBoundingClientRect();
      setBox(r ? { left: r.left, top: r.top, right: r.right, bottom: r.bottom } : null);
    };
    measure();
    window.addEventListener("resize", measure);
    window.addEventListener("scroll", measure, true);
    return () => {
      window.removeEventListener("resize", measure);
      window.removeEventListener("scroll", measure, true);
    };
  }, [key]);
  return box;
}

type StepsProps = {
  steps: TourStep[];
  // wide says the menu is on the left, so a step stands beside its entry and
  // not under it.
  wide: boolean;
  onEnd: () => void;
  // onCloseAutoFocus places the focus once the tour is over.
  onCloseAutoFocus: (e: Event) => void;
};

export function TourSteps({ steps, wide, onEnd, onCloseAutoFocus }: StepsProps) {
  const [at, setAt] = React.useState(0);
  // The steps get fewer when the window becomes narrow under the tour.
  const i = Math.min(at, steps.length - 1);
  const step = steps[i];
  const last = i === steps.length - 1;
  const box = useBox(step.key);
  // Each step puts the focus on what goes on, so Back takes none away with it.
  const next = React.useRef<HTMLButtonElement>(null);
  React.useEffect(() => { next.current?.focus(); }, [i]);
  const stay = (e: Event) => e.preventDefault();

  const place: React.CSSProperties = !box ? {}
    : !wide ? { left: 16, right: 16, top: box.bottom + 14 }
      : step.key === "console" ? { left: box.right + 18, width: 300, bottom: window.innerHeight - box.bottom }
        : { left: box.right + 18, width: 300, top: box.top - 4 };
  return (
    <DialogPrimitive.Root open onOpenChange={(open) => { if (!open) onEnd(); }}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 z-50" />
        {box && (
          <div
            className="pointer-events-none fixed z-50 rounded-md shadow-[0_0_0_2px_var(--accent),0_0_0_9999px_#000a] motion-safe:transition-[left,top,width,height] motion-safe:duration-200"
            style={{ left: box.left, top: box.top, width: box.right - box.left, height: box.bottom - box.top }}
            aria-hidden="true"
            data-tour-spot={step.key}
          />
        )}
        <DialogPrimitive.Content
          className={CARD}
          style={place}
          onOpenAutoFocus={(e) => { e.preventDefault(); next.current?.focus(); }}
          onCloseAutoFocus={onCloseAutoFocus}
          onPointerDownOutside={stay}
          onInteractOutside={stay}
          data-tour-step={step.key}
        >
          {/* The dialog is named when it opens, and the next steps are said as its text changes. */}
          <div className="grid gap-2" aria-live="polite" aria-atomic="true">
            <DialogPrimitive.Title className="m-0 text-read font-semibold">{step.title}</DialogPrimitive.Title>
            <DialogPrimitive.Description className="m-0 text-dense">{step.text}</DialogPrimitive.Description>
          </div>
          <div className={LINE}>
            <span className={PLACE}>{W.tourPlace(i + 1, steps.length)}</span>
            {!last && <Button variant="ghost" size="sm" onClick={onEnd}>{W.SKIP}</Button>}
            {i > 0 && <Button variant="outline" size="sm" onClick={() => setAt(i - 1)}>{W.BACK}</Button>}
            <Button ref={next} size="sm" onClick={() => (last ? onEnd() : setAt(i + 1))}>{last ? W.DONE : W.NEXT}</Button>
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
