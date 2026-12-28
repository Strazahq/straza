import * as React from "react";
import { DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { cn } from "@/lib/utils";

// The window of the publish dialog: a head and a foot that stay in view and
// a body that scrolls between them. On a phone it fills the screen. The
// dialog before the publish and its run after it share the parts, so the
// window keeps its shape when one gives way to the other.

export const WINDOW = "top-0 left-0 flex h-dvh max-w-none translate-x-0 translate-y-0 flex-col gap-0 overflow-hidden rounded-none border-0 p-0 " +
  "sm:top-[50%] sm:left-[50%] sm:h-auto sm:max-h-[calc(100dvh-3rem)] sm:max-w-[min(760px,calc(100%-2rem))] sm:translate-x-[-50%] sm:translate-y-[-50%] sm:rounded-md sm:border";

export const Head = ({ children }: { children: React.ReactNode }) => (
  <DialogHeader className="gap-2.5 border-b border-border bg-card px-5 pt-4 pr-12 pb-3.5 text-left">{children}</DialogHeader>
);

// Body is a grid of full-height rows, because a column that shrinks its
// parts would cut a table off on a phone. With nothing in it, it takes no room.
export const Body = ({ children, className }: { children: React.ReactNode; className?: string }) => (
  <div className={cn("grid min-h-0 flex-1 auto-rows-max grid-cols-[minmax(0,1fr)] content-start gap-5 overflow-y-auto px-5 py-5 empty:hidden", className)}>{children}</div>
);

export const Foot = ({ children, className }: { children: React.ReactNode; className?: string }) => (
  <DialogFooter className={cn("flex-row flex-wrap items-center justify-end border-t border-border bg-card px-5 py-3.5", className)}>{children}</DialogFooter>
);
