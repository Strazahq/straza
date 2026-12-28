import * as React from "react";

// PathText draws the request of a tool, its method and its path, so that a
// long path breaks after a slash and never inside a word. A part that is
// longer than its line still breaks, because the box around it says so with
// PATH_WRAP. The text is one element, because each piece between two break
// points would else be a column of its own in a box that lays out its
// children in a row, as the tag around a request does.
export const PATH_WRAP = "whitespace-normal [overflow-wrap:anywhere]";

export function PathText({ children }: { children: string }) {
  const parts = children.split("/");
  return <span className="min-w-0">{parts.map((part, i) => <React.Fragment key={i}>{part}{i < parts.length - 1 && <>/<wbr /></>}</React.Fragment>)}</span>;
}
