import { CheckIcon, ChevronDownIcon, type LucideIcon } from "lucide-react";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";

// BAR_BUTTON is the look of a button in the bar over a list.
export const BAR_BUTTON = "gap-1.5 border-border px-3 font-normal shadow-none has-[>svg]:px-3 aria-expanded:bg-pill dark:border-border [&_svg]:text-muted-foreground";

// PickMenu is a button that names the choice that holds, and a menu of the
// others. The arrow keys, Enter and Escape are the menu's own.
export function PickMenu<T extends string | number>({ label, text, icon: Icon, value, options, onPick }: {
  label: string; text: string; icon?: LucideIcon; value: T; options: { value: T; label: string }[]; onPick: (value: T) => void;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline" className={BAR_BUTTON}>{Icon && <Icon />}{text}<ChevronDownIcon className="size-3.5" /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" aria-label={label} className="min-w-[190px] border-border bg-background dark:bg-secondary">
        {options.map((o) => (
          <DropdownMenuItem key={o.value} role="menuitemradio" aria-checked={o.value === value} onSelect={() => onPick(o.value)} className="h-8 cursor-pointer rounded-md focus:bg-pill">
            <span className="flex-1">{o.label}</span>
            <span className="flex size-3.5">{o.value === value && <CheckIcon className="size-3.5 text-link" aria-hidden="true" />}</span>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
