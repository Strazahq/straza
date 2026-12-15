import * as React from "react";
import type { ApiError } from "@/lib/api";
import { NAME_RE } from "@/lib/manifest";
import { importOpenAPI } from "@/lib/rest-api";
import { NO_SELECTION, type OpenAPIImport, type Selection, carried, keysOf } from "@/lib/rest-model";
import { RECHECK_UNREACHABLE } from "./use-install";

// RestImport is the OpenAPI file of a REST API server as the wizard holds
// it: the file's name, the import route's answer for it, null before one,
// whether the route is reading it, the route's refusal, and the admin's
// ticks and edits.
export type RestImport = { fileName: string; answer: OpenAPIImport | null; pending: boolean; error: string; selection: Selection };

const NONE: RestImport = { fileName: "", answer: null, pending: false, error: "", selection: NO_SELECTION };

// useRestImport reads the file through the import route under the server's
// name, once a file is chosen and the name passes the name rule, and again
// when the name changes or another file is chosen. The browser reads the
// file once, and its bytes are sent again for a new name. Each answer
// keeps the ticks and edits of the operations it still holds. An answer to
// a read that a later one replaced is dropped. onAnswer is told each
// answer, and whether it is the first of a newly chosen file.
export function useRestImport(onAnswer: (answer: OpenAPIImport, fresh: boolean) => void) {
  const [state, setState] = React.useState<RestImport>(NONE);
  const bytes = React.useRef<ArrayBuffer | null>(null);
  // asked is the name the last read went out under, and fresh says no read
  // of the chosen file has answered yet.
  const asked = React.useRef("");
  const fresh = React.useRef(false);
  const seq = React.useRef(0);
  const told = React.useRef(onAnswer);
  React.useLayoutEffect(() => {
    told.current = onAnswer;
  });

  const read = (name: string) => {
    const file = bytes.current;
    if (!file) return;
    const n = ++seq.current;
    asked.current = name;
    setState((s) => ({ ...s, pending: true, error: "" }));
    importOpenAPI(name, file).then(
      (answer) => {
        if (n !== seq.current) return;
        const first = fresh.current;
        fresh.current = false;
        setState((s) => ({ ...s, answer, pending: false, error: "", selection: carried(s.selection, keysOf(answer.tools)) }));
        told.current(answer, first);
      },
      (e) => {
        if (n !== seq.current) return;
        const err = e as ApiError;
        setState((s) => ({ ...s, answer: null, pending: false, error: err.status === 401 ? "" : err.unreachable ? RECHECK_UNREACHABLE : err.message }));
      },
    );
  };

  // choose takes a file the drop zone read, and reads it under name when
  // the name passes the rule.
  const choose = (fileName: string, file: ArrayBuffer, name: string) => {
    bytes.current = file;
    fresh.current = true;
    asked.current = "";
    seq.current++;
    setState((s) => ({ ...s, fileName, answer: null, pending: false, error: "" }));
    if (NAME_RE.test(name)) read(name);
  };

  // rename reads the file again under a name that passes the rule and
  // differs from the last one asked.
  const rename = (name: string) => {
    if (bytes.current && NAME_RE.test(name) && name !== asked.current) read(name);
  };

  const select = (update: (s: Selection) => Selection) => setState((s) => ({ ...s, selection: update(s.selection) }));

  const reset = () => {
    seq.current++;
    bytes.current = null;
    asked.current = "";
    fresh.current = false;
    setState(NONE);
  };

  return { ...state, choose, rename, select, reset };
}
