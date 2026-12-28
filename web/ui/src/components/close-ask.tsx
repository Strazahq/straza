import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle } from "@/components/ui/alert-dialog";
import { DANGER_FILL } from "@/components/ui/button";
import { KEEP_EDITING } from "@/lib/role-words";
import { CLOSE_BODY, CLOSE_DROP, CLOSE_TITLE } from "@/lib/save-words";

// CloseAsk is the question an editor asks before it closes on a change that
// no draft holds. onDrop closes the editor.
export function CloseAsk({ open, onOpenChange, onDrop }: { open: boolean; onOpenChange: (open: boolean) => void; onDrop: () => void }) {
  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent className="sm:max-w-[560px]" data-close-ask>
        <AlertDialogHeader>
          <AlertDialogTitle>{CLOSE_TITLE}</AlertDialogTitle>
          <AlertDialogDescription>{CLOSE_BODY}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{KEEP_EDITING}</AlertDialogCancel>
          <AlertDialogAction className={DANGER_FILL} onClick={onDrop}>{CLOSE_DROP}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
