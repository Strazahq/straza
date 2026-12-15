import { describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { OpenAPIDrop } from "./openapi-drop";
import { TooltipProvider } from "@/components/ui/tooltip";
import { OPENAPI_MAX_BYTES } from "@/lib/rest-api";
import type { OpenAPIImport } from "@/lib/rest-model";
import { DROP_SAY, FILE_HINT, FILE_LABEL, FILE_MISSING, OPENAPI_TOO_LARGE } from "@/lib/rest-words";
import { INVOICES } from "@/test/rest-fixture";

// The drop zone of the OpenAPI file: a file dropped on it or chosen through
// its button is read in the browser and handed up with its name.

type Props = { fileName?: string; answer?: OpenAPIImport | null; pending?: boolean; checked?: boolean; error?: string };

function draw({ fileName = "", answer = null, pending = false, checked = false, error }: Props = {}) {
  const onFile = vi.fn<(name: string, bytes: ArrayBuffer) => void>();
  render(<TooltipProvider><OpenAPIDrop id="f-openapi" fileName={fileName} answer={answer} pending={pending} checked={checked} error={error} onFile={onFile} /></TooltipProvider>);
  return onFile;
}

const zone = () => document.querySelector("[data-openapi-drop]") as HTMLElement;
const input = () => screen.getByLabelText(DROP_SAY, { selector: "input" }) as HTMLInputElement;
const say = () => document.getElementById("f-openapi-say")?.textContent;
const help = () => screen.getByRole("button", { name: "Help: " + FILE_LABEL });
const file = (text: string, name = "invoicely.json") => new File([text], name, { type: "application/json" });
const seen = (got: ArrayBuffer) => new TextDecoder().decode(got);

describe("the drop zone before a read", () => {
  it("says what to drop and where, with what it takes behind the help beside the label", async () => {
    draw();
    expect(screen.getByText(FILE_LABEL).tagName).toBe("LABEL");
    expect(document.querySelector("[data-drop-say]")?.textContent).toBe(DROP_SAY);
    expect(screen.getByRole("button", { name: "choose one" })).toBeTruthy();
    expect(say()).toBeUndefined();
    expect(screen.queryByText(FILE_HINT)).toBeNull();
    expect(screen.getByText(FILE_LABEL).nextElementSibling).toBe(help());
    await userEvent.click(help());
    expect(screen.getByRole("tooltip").textContent).toBe(FILE_HINT);
    expect(zone().querySelector("[data-file-name]")).toBeNull();
  });

  it.each<[string, Props, string | undefined]>([
    ["a step checked with no file", { checked: true }, FILE_MISSING],
    ["a step not checked yet", { checked: false }, undefined],
    ["a refusal of the route", { error: "the file is not valid JSON: unexpected end of JSON input" }, "the file is not valid JSON: unexpected end of JSON input"],
    ["a refusal of the route on a checked step", { checked: true, error: "Straza: this file was not read." }, "Straza: this file was not read."],
    ["a checked step after a read", { checked: true, fileName: "invoicely.json", answer: INVOICES }, undefined],
  ])("says under the zone, for %s, its sentence or none", (_case, props, want) => {
    draw(props);
    expect(say()).toBe(want);
    expect(screen.getByRole("button", { name: "choose one" }).getAttribute("aria-describedby")).toBe(want ? "f-openapi-say" : null);
    expect(help()).toBeTruthy();
  });
});

describe("a file chosen", () => {
  it("opens the chooser from the keyboard on the button, after the help", async () => {
    draw();
    const user = userEvent.setup();
    const opened = vi.spyOn(input(), "click");
    await user.tab();
    expect(document.activeElement).toBe(help());
    await user.tab();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "choose one" }));
    await user.keyboard("{Enter}");
    expect(opened).toHaveBeenCalledTimes(1);
    await user.keyboard(" ");
    expect(opened).toHaveBeenCalledTimes(2);
  });

  it("keeps the hidden input out of the tab order", () => {
    draw();
    expect(input().tabIndex).toBe(-1);
    expect(input().type).toBe("file");
  });

  it("opens the chooser on a click on the empty zone", async () => {
    const user = userEvent.setup();
    draw();
    const opened = vi.spyOn(input(), "click");
    await user.click(zone());
    expect(opened).toHaveBeenCalledTimes(1);
  });

  it("does not open the chooser on a click on the zone after a read", async () => {
    const user = userEvent.setup();
    draw({ fileName: "invoicely.json", answer: INVOICES });
    const opened = vi.spyOn(input(), "click");
    await user.click(zone());
    expect(opened).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: "choose one" }));
    expect(opened).toHaveBeenCalledTimes(1);
  });

  it("hands up the name and the bytes of the chosen file", async () => {
    const onFile = draw();
    await userEvent.setup().upload(input(), file('{"openapi":"3.1.0"}'));
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
    expect(onFile.mock.calls[0][0]).toBe("invoicely.json");
    expect(seen(onFile.mock.calls[0][1])).toBe('{"openapi":"3.1.0"}');
  });

  it("hands up the same file chosen twice", async () => {
    const onFile = draw();
    const user = userEvent.setup();
    await user.upload(input(), file("{}"));
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
    await user.upload(input(), file("{}"));
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(2));
  });
});

describe("a file dropped", () => {
  // jsdom has no DragEvent, so a dragleave with the element the file moved
  // onto is a mouse event of that type.
  const leave = (to: Element) => act(() => void zone().dispatchEvent(new MouseEvent("dragleave", { bubbles: true, relatedTarget: to })));

  it("marks the zone while a file is over it", () => {
    draw();
    fireEvent.dragOver(zone(), { dataTransfer: { files: [] } });
    expect(zone().getAttribute("data-over")).toBe("true");
    leave(document.body);
    expect(zone().getAttribute("data-over")).toBeNull();
  });

  it("keeps the mark while the file moves over a part of the zone", () => {
    draw();
    fireEvent.dragOver(zone(), { dataTransfer: { files: [] } });
    leave(screen.getByRole("button", { name: "choose one" }));
    expect(zone().getAttribute("data-over")).toBe("true");
  });

  it("hands up the first file dropped and clears the mark", async () => {
    const onFile = draw();
    fireEvent.dragOver(zone(), { dataTransfer: { files: [] } });
    fireEvent.drop(zone(), { dataTransfer: { files: [file("openapi: 3.0.3\n", "invoicely.yaml"), file("{}", "other.json")] } });
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
    expect(onFile.mock.calls[0][0]).toBe("invoicely.yaml");
    expect(seen(onFile.mock.calls[0][1])).toBe("openapi: 3.0.3\n");
    expect(zone().getAttribute("data-over")).toBeNull();
  });

  it("hands up nothing for a drop that holds no file", async () => {
    const onFile = draw();
    fireEvent.drop(zone(), { dataTransfer: { files: [] } });
    await new Promise((r) => setTimeout(r, 0));
    expect(onFile).not.toHaveBeenCalled();
  });

});

// A file over 1 MiB is refused the moment it is dropped or chosen: the zone
// says the route's own 413 sentence where a refusal shows and hands up
// nothing, so no request is sent for it.
describe("a file over 1 MiB", () => {
  const big = (size: number) => new File([new Uint8Array(size)], "big.json");
  const drop = (f: File) => fireEvent.drop(zone(), { dataTransfer: { files: [f] } });
  const choose = (f: File) => userEvent.setup().upload(input(), f);

  it.each<[string, (f: File) => unknown, number, boolean]>([
    ["a dropped file of exactly 1 MiB", drop, OPENAPI_MAX_BYTES, true],
    ["a dropped file one byte over 1 MiB", drop, OPENAPI_MAX_BYTES + 1, false],
    ["a dropped file of 3 MiB", drop, 3 * OPENAPI_MAX_BYTES, false],
    ["a chosen file of exactly 1 MiB", choose, OPENAPI_MAX_BYTES, true],
    ["a chosen file one byte over 1 MiB", choose, OPENAPI_MAX_BYTES + 1, false],
  ])("takes or refuses %s", async (_case, take, size, kept) => {
    const onFile = draw();
    await take(big(size));
    if (kept) {
      await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
      expect(onFile.mock.calls[0][1].byteLength).toBe(size);
      expect(say()).toBeUndefined();
    } else {
      await waitFor(() => expect(say()).toBe(OPENAPI_TOO_LARGE));
      await new Promise((r) => setTimeout(r, 0));
      expect(onFile).not.toHaveBeenCalled();
    }
  });

  it.each<[string, Props]>([
    ["a step checked with no file", { checked: true }],
    ["a refusal of the route for the file before", { fileName: "broken.json", error: "the file is not valid JSON: unexpected end of JSON input" }],
  ])("says the sentence in place of %s", async (_case, props) => {
    const onFile = draw(props);
    drop(big(OPENAPI_MAX_BYTES + 1));
    await waitFor(() => expect(say()).toBe(OPENAPI_TOO_LARGE));
    expect(onFile).not.toHaveBeenCalled();
  });

  it("drops the sentence when the next file is taken", async () => {
    const onFile = draw();
    drop(big(OPENAPI_MAX_BYTES + 1));
    await waitFor(() => expect(say()).toBe(OPENAPI_TOO_LARGE));
    await choose(file("{}"));
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
    expect(say()).toBeUndefined();
  });
});

describe("the drop zone after a read", () => {
  it("shows the file's name and what the file holds as pills", () => {
    draw({ fileName: "invoicely.json", answer: INVOICES });
    expect(zone().querySelector("[data-file-name]")?.textContent).toBe("invoicely.json");
    expect([...zone().querySelectorAll("[data-file-count]")].map((p) => p.textContent)).toEqual(["7 operations", "5 can be tools", "2 left out"]);
    expect(document.querySelector("[data-drop-say]")?.textContent).toBe(DROP_SAY);
  });

  it("counts one operation in the singular", () => {
    draw({ fileName: "one.yaml", answer: { ...INVOICES, tools: INVOICES.tools.slice(0, 1), left_out: [] } });
    expect([...zone().querySelectorAll("[data-file-count]")].map((p) => p.textContent)).toEqual(["1 operation", "1 can be a tool", "0 left out"]);
  });

  it("shows the name of a file the route refused, with no pills", () => {
    draw({ fileName: "broken.json", error: "the file is not valid JSON: unexpected end of JSON input" });
    expect(zone().querySelector("[data-file-name]")?.textContent).toBe("broken.json");
    expect(zone().querySelectorAll("[data-file-count]")).toHaveLength(0);
  });

  it("shows a stranger's file name as text, never as markup", () => {
    draw({ fileName: "<img src=x onerror=alert(1)>.json", answer: INVOICES });
    expect(zone().querySelector("[data-file-name]")?.textContent).toBe("<img src=x onerror=alert(1)>.json");
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("the drop zone while Straza reads the file", () => {
  it("shows the file's name beside a spinner, as a status, with no pills", () => {
    draw({ fileName: "invoicely.json", pending: true });
    const status = within(zone()).getByRole("status");
    expect(status.getAttribute("aria-busy")).toBe("true");
    expect(within(status).getByText("invoicely.json")).toBeTruthy();
    expect(status.querySelector(".animate-spin")).toBeTruthy();
    expect(zone().querySelectorAll("[data-file-count]")).toHaveLength(0);
    expect(say()).toBeUndefined();
  });

  it("takes no other file until the answer is in", async () => {
    const onFile = draw({ fileName: "invoicely.json", pending: true });
    expect((screen.getByRole("button", { name: "choose one" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.drop(zone(), { dataTransfer: { files: [file("{}", "other.json")] } });
    await new Promise((r) => setTimeout(r, 0));
    expect(onFile).not.toHaveBeenCalled();
  });

  it("shows no spinner once the answer is in", () => {
    draw({ fileName: "invoicely.json", answer: INVOICES });
    expect(within(zone()).queryByRole("status")).toBeNull();
    expect(zone().querySelector(".animate-spin")).toBeNull();
  });
});

describe("a file the browser cannot read", () => {
  const unreadable = (name: string) => {
    const f = file("{}", name);
    f.arrayBuffer = () => Promise.reject(new DOMException("The file could not be read.", "NotReadableError"));
    return f;
  };

  it("names the file in the sentence under the zone and hands up nothing", async () => {
    const onFile = draw({ error: "the file is not valid JSON: unexpected end of JSON input" });
    fireEvent.drop(zone(), { dataTransfer: { files: [unreadable("moved.yaml")] } });
    await waitFor(() => expect(say()).toBe("The browser could not read moved.yaml. Choose it again."));
    expect(onFile).not.toHaveBeenCalled();
  });

  it("drops the sentence when the next file is read", async () => {
    const onFile = draw();
    fireEvent.drop(zone(), { dataTransfer: { files: [unreadable("<b>moved</b>.yaml")] } });
    await waitFor(() => expect(say()).toBe("The browser could not read <b>moved</b>.yaml. Choose it again."));
    expect(document.querySelector("b")).toBeNull();
    await userEvent.setup().upload(input(), file("{}"));
    await waitFor(() => expect(onFile).toHaveBeenCalledTimes(1));
    expect(say()).toBeUndefined();
  });
});
