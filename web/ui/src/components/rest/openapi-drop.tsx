import * as React from "react";
import { FileIcon, Loader2Icon, UploadIcon } from "lucide-react";
import { Pill, Tag } from "@/components/chip";
import { HelpTip } from "@/components/help-tip";
import { Button } from "@/components/ui/button";
import { CAPS, ERROR } from "@/components/wizard/parts";
import { OPENAPI_MAX_BYTES } from "@/lib/rest-api";
import type { OpenAPIImport } from "@/lib/rest-model";
import { CHOOSE_ONE, DROP_SAY, FILE_HINT, FILE_LABEL, FILE_MISSING, OPENAPI_TOO_LARGE, canBeTools, leftOutWords, operationsWords, unreadFile } from "@/lib/rest-words";
import { cn } from "@/lib/utils";

export type OpenAPIDropProps = {
  // id is the id of the hidden file input, and id + "-say" the sentence
  // under the zone when there is one.
  id: string;
  // fileName is the name of the file read last, or "".
  fileName: string;
  // answer is what the import route read from that file, null before.
  answer: OpenAPIImport | null;
  // pending says the route is reading the file, so the zone takes no
  // other file until it answers.
  pending: boolean;
  // checked says the step was checked, so a missing file is said.
  checked: boolean;
  // error is the route's refusal of the file, as it came.
  error?: string;
  onFile: (name: string, bytes: ArrayBuffer) => void;
};

// The part of the sentence before and after the button that opens the
// chooser.
const [LEAD, TAIL] = DROP_SAY.split(CHOOSE_ONE);

// OpenAPIDrop is the drop zone of the OpenAPI file of a REST API server,
// under its label with what it takes behind the help beside it: a file
// dropped on it, or chosen through its button, is read in the browser and
// handed up with its name. A file over 1 MiB is not handed up, and the
// zone says the route's own 413 sentence. While the route reads a file, the
// zone shows its name beside a spinner. After a read it names the file and
// what the file holds.
export function OpenAPIDrop({ id, fileName, answer, pending, checked, error, onFile }: OpenAPIDropProps) {
  const input = React.useRef<HTMLInputElement>(null);
  const [over, setOver] = React.useState(false);
  // refused is the sentence for a file the zone did not take, one over the
  // route's limit or one the browser could not read, which is said until
  // the next file is taken.
  const [refused, setRefused] = React.useState("");
  const read = answer !== null;
  const choose = () => input.current?.click();
  const take = (file: File | undefined) => {
    if (!file || pending) return;
    // A file over the limit is not read or handed up, so the wizard and the
    // Change tools sheet keep no such file and send no request for it.
    if (file.size > OPENAPI_MAX_BYTES) {
      setRefused(OPENAPI_TOO_LARGE);
      return;
    }
    setRefused("");
    file.arrayBuffer().then(
      (bytes) => onFile(file.name, bytes),
      () => setRefused(unreadFile(file.name)),
    );
  };
  const say = refused || error || (checked && !read && !pending ? FILE_MISSING : "");
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-2">
        <label htmlFor={id} className={CAPS}>{FILE_LABEL}</label>
        <HelpTip label={FILE_LABEL} text={FILE_HINT} />
      </div>
      <div
        data-openapi-drop
        data-over={over || undefined}
        onClick={read || pending ? undefined : choose}
        onDragOver={(e) => {
          e.preventDefault();
          setOver(true);
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setOver(false);
        }}
        onDrop={(e) => {
          e.preventDefault();
          setOver(false);
          take(e.dataTransfer.files[0]);
        }}
        className={cn(
          "flex flex-col items-start gap-2 rounded-md border-[1.5px] border-dashed border-input bg-card px-4 py-3.5",
          read || pending ? "border-solid border-border" : "cursor-pointer hover:border-link",
          over && "border-link",
        )}
      >
        {fileName && pending && (
          <div role="status" aria-busy="true" className="flex flex-wrap items-center gap-1.5">
            <Tag icon={FileIcon} data-file-name>{fileName}</Tag>
            <Loader2Icon className="size-4 animate-spin text-muted-foreground" aria-hidden="true" />
          </div>
        )}
        {fileName && !pending && (
          <div className="flex flex-wrap items-center gap-1.5">
            <Tag icon={FileIcon} data-file-name>{fileName}</Tag>
            {answer && (
              <>
                <Pill data-file-count>{operationsWords(answer.tools.length + answer.left_out.length)}</Pill>
                <Pill data-file-count>{canBeTools(answer.tools.length)}</Pill>
                <Pill data-file-count>{leftOutWords(answer.left_out.length)}</Pill>
              </>
            )}
          </div>
        )}
        <div className={cn("flex items-center gap-2", read || pending ? "text-caption text-muted-foreground" : "text-dense text-text-2")}>
          <UploadIcon className={read || pending ? "size-3.5" : "size-4"} aria-hidden="true" />
          <span data-drop-say>
            {LEAD}
            <Button
              type="button"
              variant="link"
              disabled={pending}
              aria-describedby={say ? id + "-say" : undefined}
              onClick={(e) => {
                e.stopPropagation();
                choose();
              }}
              className={cn("h-auto p-0 align-baseline font-normal text-link underline", (read || pending) && "text-caption")}
            >
              {CHOOSE_ONE}
            </Button>
            {TAIL}
          </span>
        </div>
      </div>
      <input
        ref={input}
        id={id}
        type="file"
        tabIndex={-1}
        aria-label={DROP_SAY}
        className="sr-only"
        onChange={(e) => {
          take(e.target.files?.[0]);
          e.target.value = "";
        }}
      />
      {say && <p id={id + "-say"} className={ERROR}>{say}</p>}
    </div>
  );
}
