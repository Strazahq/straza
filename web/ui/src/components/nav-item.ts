import { cn } from "@/lib/utils";

// navItem is the look of one entry of a left menu, the console's and the
// self-service page's. The mark of the open one stands in
// console-layout.css.
export const navItem = (on: boolean) => cn(
  "flex min-h-9 items-center gap-3 rounded-md px-3 py-2 text-dense outline-none focus-visible:ring-2 focus-visible:ring-ring/50",
  on ? "bg-accent-bg font-semibold text-link [&>svg]:text-link" : "text-text-2 hover:bg-secondary/60 hover:text-foreground",
);
