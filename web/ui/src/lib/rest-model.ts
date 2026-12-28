// The model of a REST API server's tools in the console: the answer of the
// OpenAPI import route, which tools the admin ticks with the edits of each,
// the console's own checks of the fields, and the runtime block of kind
// rest that goes out in the manifest (SPEC.md section 9).
import type { Credential, ManifestDoc, RestAddress } from "./api";
import { type FileLimit, fileLimits, requestWords } from "./file-words";
import {
  BASE_EMPTY, BASE_HTTPS, BASE_PARTS, DESCRIBE, HEADER_BAD, IN_BODY, NAME_RULE, NAME_THE_HEADER, OVER_LIMIT, PICK_ONE, READ_OFF, TYPE_AGAIN, VALUE_BAD, VALUE_MISSING,
  credentialTravels, fromNotTicked, headerFrames, headerMissing, headerOverrides, HEADER_HOST, listedTwice, onlyStraza, otherMethod, servedTooLong, twinNamed,
} from "./rest-words";

// RestToolDoc is one tool of runtime.rest.tools in the manifest's JSON form,
// manager.RestTool. The console edits its name, description and access and
// the descriptions of its parameters and body members, and every other
// member, known or not, goes back as it came. A request holds a path, or an
// address in its place.
export type RestToolDoc = {
  name: string;
  access: string;
  description: string;
  request: { method: string; path?: string; address?: RestAddress; encoding?: string; [member: string]: unknown };
  params?: Record<string, Record<string, unknown>>;
  body?: Record<string, unknown>;
  responseHeaders?: string[];
  maxResponseBytes?: number;
  [member: string]: unknown;
};

// ImportTool is one operation of the file as a tool, with the operation's
// tags and the codes of what the conversion changed, such as
// name-shortened. names holds, by the code, the arguments or headers that a
// note is about.
export type ImportTool = { tool: RestToolDoc; tags: string[]; notes: string[]; names?: Record<string, string[]> };

// LeftOutOp is one operation a REST API server cannot take, and why. Its
// method is "" for a path whose entry holds no operation.
export type LeftOutOp = { method: string; path: string; reason: string; tags: string[] };

// OpenAPIImport is the answer of POST /v1/admin/apps/import/openapi, the
// schema OpenAPIImport of pkg/api/openapi.yaml.
export type OpenAPIImport = {
  name: string;
  title: string;
  version: string;
  base_url: string;
  servers: string[];
  credential: Credential | null;
  credential_note: string;
  tools: ImportTool[];
  left_out: LeftOutOp[];
  incomplete: boolean;
};

export type RestHeader = { name: string; value: string };

// RestBlock is straza.runtime.rest. A stored block may hold members this
// console does not know, and they go back as they came.
export type RestBlock = { baseUrl: string; headers?: RestHeader[]; tools: RestToolDoc[]; [member: string]: unknown };

export type RestRuntime = { kind: "rest"; rest: RestBlock };

// ToolEdit holds the fields the admin changed of one tool, and only those.
// params holds the edited description of each parameter by its key, and
// body that of each member of the body by its name.
export type ToolEdit = { name?: string; description?: string; access?: string; params?: Record<string, string>; body?: Record<string, string> };

// Selection is what the admin did to the tools: the keys ticked and the
// edits of each key. A key is the tool's method and path, so a second read
// of the file, under another server name or from a newer file, keeps both
// for each operation it still holds. Every change makes a new Selection
// and keeps the edit of each other key as the same object.
export type Selection = { ticked: ReadonlySet<string>; edits: ReadonlyMap<string, ToolEdit> };

export const NO_SELECTION: Selection = { ticked: new Set(), edits: new Map() };

// The limits of a rest runtime that the console checks itself.
const MAX_TOOLS = 200;
const MAX_SERVED = 64;
const TOOL_NAME_RE = /^[A-Za-z0-9_.-]{1,61}$/;
const HEADER_RE = /^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,64}$/;
// OVERRIDE_HEADERS is overrideHeaders of internal/manager/manifest_rest.go:
// headers that make an API run the request under another method.
// FRAMING_HEADERS are the names of its refusedHeaders that shape the
// request, other than Host and the three a credential travels in.
const OVERRIDE_HEADERS = new Set(["x-http-method-override", "x-http-method", "x-method-override"]);
const FRAMING_HEADERS = new Set(["content-length", "content-type", "transfer-encoding", "connection", "upgrade", "te", "trailer"]);
// STRAZA_HEADERS are the names of refusedHeaders other than Host: a
// credential travels in the first three, and the others frame the request.
const STRAZA_HEADERS = new Set(["authorization", "proxy-authorization", "cookie", ...FRAMING_HEADERS]);
// MAX_HEADERS is maxRestHeaders, and HEADER_VALUE_RE the value strazad
// takes: 1 to 1,024 characters of printable ASCII, a space or a tab.
export const MAX_HEADERS = 16;
const HEADER_VALUE_RE = /^[\t\x20-\x7e]{1,1024}$/;
// MASK is redact.Mark, the text Straza answers in place of a value it
// hides. A text holding it, or an address whose query or fragment Straza
// hid as "?…" or "#…", holds a mask.
const MASK = "[REDACTED]";
export const holdsMask = (s: string) => s.includes(MASK) || s.includes("?…") || s.includes("#…");

// keysOf answers the key of each tool, its request in words. A second tool
// of the same method and path, which a file can hold when two of its paths
// differ only in how they write a place, gets its place in the list
// added, so no two rows share a tick.
export function keysOf(tools: ImportTool[]): string[] {
  const seen = new Set<string>();
  return tools.map(({ tool }, i) => {
    const key = requestWords(tool.request);
    const unique = seen.has(key) ? key + " #" + (i + 1) : key;
    seen.add(unique);
    return unique;
  });
}

export function withTick(s: Selection, key: string, on: boolean): Selection {
  const ticked = new Set(s.ticked);
  if (on) ticked.add(key);
  else ticked.delete(key);
  return { ticked, edits: s.edits };
}

// withEdit adds edit to the edits of key. The descriptions of parameters
// and body members add to the ones edited before.
export function withEdit(s: Selection, key: string, edit: ToolEdit): Selection {
  const old = s.edits.get(key);
  const next: ToolEdit = { ...old, ...edit };
  if (edit.params) next.params = { ...old?.params, ...edit.params };
  if (edit.body) next.body = { ...old?.body, ...edit.body };
  const edits = new Map(s.edits);
  edits.set(key, next);
  return { ticked: s.ticked, edits };
}

// carried answers s with the ticks and edits of the keys a new read holds,
// and without the others.
export function carried(s: Selection, keys: string[]): Selection {
  const present = new Set(keys);
  return {
    ticked: new Set([...s.ticked].filter((k) => present.has(k))),
    edits: new Map([...s.edits].filter(([k]) => present.has(k))),
  };
}

// applied answers the tool with the edit's fields in place of its own. An
// edited description of a parameter goes to params.KEY.description, and one
// of a body member to body.properties.NAME.description, where the manifest
// holds them. An edit of a parameter or member the tool does not hold, or
// of a member whose schema is not a mapping, changes nothing. A body that
// is one file is the member body, whose description is the body's own. The
// maps are built with Object.fromEntries, so a key such as __proto__ stays a
// key.
export function applied(tool: RestToolDoc, edit: ToolEdit | undefined): RestToolDoc {
  if (!edit) return tool;
  const out: RestToolDoc = { ...tool, name: edit.name ?? tool.name, description: edit.description ?? tool.description, access: edit.access ?? tool.access };
  if (edit.params && tool.params) out.params = described(tool.params, edit.params) as RestToolDoc["params"];
  const props = propertiesOf(tool.body);
  if (edit.body && props) out.body = { ...tool.body, properties: described(props, edit.body) };
  else if (edit.body && isOneFile(tool.body)) out.body = described({ [IN_BODY]: tool.body }, edit.body)[IN_BODY] as RestToolDoc["body"];
  return out;
}

// described answers the map with the description of each entry edits
// names, for an entry that is a mapping.
function described(map: Record<string, unknown>, edits: Record<string, string>): Record<string, unknown> {
  return Object.fromEntries(Object.entries(map).map(([k, v]) => [k, Object.hasOwn(edits, k) && isMapping(v) ? { ...v, description: edits[k] } : v]));
}

const isMapping = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

// propertiesOf answers the properties of a body, or null for a body
// without named members, such as one of type array.
const propertiesOf = (body: Record<string, unknown> | undefined) => (body && isMapping(body.properties) ? body.properties : null);

// isOneFile says whether a body is one file and nothing else, with the mark
// on the body itself. The agent gives it in the argument body.
const isOneFile = (body: unknown) => isMapping(body) && body["x-straza-file"] !== undefined;

// Member is one parameter or body member of a tool: its key, where it
// travels, whether it is required, its description, or null for a body
// member whose schema has no place for one, and the limits of the files it
// takes, when it takes any.
export type Member = { place: "params" | "body"; name: string; where: string; required: boolean; description: string | null; files?: FileLimit[] };

// membersOf answers the parameters of a tool in their order, then the
// members of its body, or the body itself when it is one file.
export function membersOf(tool: RestToolDoc): Member[] {
  const out: Member[] = Object.entries(tool.params ?? {}).map(([name, p]) => ({
    place: "params",
    name,
    where: typeof p.in === "string" ? p.in : "",
    required: p.required === true,
    description: typeof p.description === "string" ? p.description : "",
  }));
  const props = propertiesOf(tool.body);
  const listed = tool.body?.required;
  const required: unknown[] = Array.isArray(listed) ? listed : [];
  for (const [name, schema] of Object.entries(props ?? {})) {
    const description = isMapping(schema) ? (typeof schema.description === "string" ? schema.description : "") : null;
    out.push({ place: "body", name, where: IN_BODY, required: required.includes(name), description, ...filesOf(schema) });
  }
  if (isOneFile(tool.body)) out.push({ place: "body", name: IN_BODY, where: IN_BODY, required: true, description: typeof tool.body?.description === "string" ? tool.body.description : "", ...filesOf(tool.body) });
  return out;
}

// filesOf answers the limits of the files a schema takes, as the member of
// a Member or a KeyChange, and none for a schema that takes no file.
function filesOf(schema: unknown): { files?: FileLimit[] } {
  const files = fileLimits(schema);
  return files.length ? { files } : {};
}

// tickedTools answers the ticked tools with their edits, in the order of
// the list. A tool that sends a file to an address names the tools its
// address comes from by their names after the edits.
export function tickedTools(tools: ImportTool[], s: Selection): RestToolDoc[] {
  const keys = keysOf(tools);
  return tools.flatMap(({ tool }, i) => {
    if (!s.ticked.has(keys[i])) return [];
    const out = applied(tool, s.edits.get(keys[i]));
    const from = addressFrom(tool, tools, s);
    if (!from.length) return [out];
    return [{ ...out, request: { ...out.request, address: { ...out.request.address, from: Object.fromEntries(from.map((f) => [f.name, f.place])) } } }];
  });
}

// AddressFrom is one tool whose answer holds the address another tool sends
// a file to: its name after the edits, the place of the address in the
// answer, and whether the tool is ticked.
export type AddressFrom = { name: string; place: string; ticked: boolean };

// addressFrom answers the tools the address of tool comes from, in the
// document's order, and none for a tool with a path. A name in the document
// means the row stored under it, the first of the list, and follows that
// row's rename. While that row is not ticked, another ticked tool of the
// name stands for it, such as the file's own under a new path.
export function addressFrom(tool: RestToolDoc, tools: ImportTool[], s: Selection): AddressFrom[] {
  const from = Object.entries(tool.request.address?.from || {});
  if (!from.length) return [];
  const keys = keysOf(tools);
  const nameOf = (i: number) => s.edits.get(keys[i])?.name || tools[i].tool.name;
  return from.map(([stored, place]) => {
    const i = tools.findIndex((t) => t.tool.name === stored);
    if (i >= 0 && s.ticked.has(keys[i])) return { name: nameOf(i), place, ticked: true };
    if (tools.some((_, j) => s.ticked.has(keys[j]) && nameOf(j) === stored)) return { name: stored, place, ticked: true };
    return { name: i < 0 ? stored : nameOf(i), place, ticked: false };
  });
}

// addressProblem says that a tool the address comes from is not ticked, the
// first one, or "".
export function addressProblem(from: AddressFrom[]): string {
  const gone = from.find((f) => !f.ticked);
  return gone ? fromNotTicked(gone.name) : "";
}

// restRuntime answers the runtime block of kind rest of a new server, with
// the fixed headers in their order and no headers member for none.
export const restRuntime = (baseUrl: string, tools: RestToolDoc[], headers: RestHeader[] = []): RestRuntime =>
  ({ kind: "rest", rest: headers.length ? { baseUrl, headers, tools } : { baseUrl, tools } });

// editHeaders answers a copy of a stored server's document with headers as
// the fixed headers of its rest block, no headers member for none, and
// every other member as it came.
export function editHeaders(doc: ManifestDoc, headers: RestHeader[]): ManifestDoc {
  const out = JSON.parse(JSON.stringify(doc)) as ManifestDoc;
  const rest = out.straza?.runtime?.rest as RestBlock | undefined;
  if (rest && headers.length) rest.headers = JSON.parse(JSON.stringify(headers)) as RestHeader[];
  else if (rest) delete rest.headers;
  return out;
}

// credentialHeader answers the header the document's credential travels
// in, or "" when it travels in none.
export function credentialHeader(doc: ManifestDoc): string {
  const inject = doc.straza?.credential?.inject;
  return inject?.as === "header" ? inject.name || "" : "";
}

// HeaderRow is one fixed header as the admin edits it: the name and the
// value as typed, and for a stored header whose value Straza answered
// masked, the name it is stored under in hidden, else "". id tells the
// rows apart while they are edited.
export type HeaderRow = { id: number; name: string; value: string; hidden: string };

let rowIds = 0;

// headerRow answers a new empty row.
export const headerRow = (): HeaderRow => ({ id: ++rowIds, name: "", value: "", hidden: "" });

// headerRows answers the rows of the stored headers in their order. A
// value that arrived as the mask reads as an empty value.
export const headerRows = (stored: RestHeader[] | undefined): HeaderRow[] =>
  (stored || []).map((h) => ({ ...headerRow(), name: h.name, ...(h.value === MASK ? { hidden: h.name } : { value: h.value }) }));

// keepsMask says a row sends the mask back: its value was hidden, its name
// is the stored one and its field is still empty. strazad puts the stored
// value back by the header's name.
const keepsMask = (r: HeaderRow) => r.hidden !== "" && r.value === "" && r.name.trim() === r.hidden;

// blank says nothing was typed in a row, which the document leaves out.
const blank = (r: HeaderRow) => r.name.trim() === "" && r.value === "" && r.hidden === "";

// restHeaders answers the headers the rows write, in their order, with the
// names trimmed.
export const restHeaders = (rows: HeaderRow[]): RestHeader[] =>
  rows.filter((r) => !blank(r)).map((r) => ({ name: r.name.trim(), value: keepsMask(r) ? MASK : r.value }));

// HeaderSay is the sentence under a row and the field it is about.
export type HeaderSay = { text: string; field: "name" | "value" };

// headerProblems answers the sentence of each row, or null, in strazad's
// order: the name's form, a name listed twice without regard to case, a
// method override, a name only Straza sets, the header the credential
// travels in, then the value. A name that marks a secret is left to
// strazad.
export function headerProblems(rows: HeaderRow[], credential: string): (HeaderSay | null)[] {
  const seen = new Set<string>();
  const cred = credential.toLowerCase();
  return rows.map((r) => {
    if (blank(r)) return null;
    const name = r.name.trim(), low = name.toLowerCase();
    const twice = seen.has(low);
    seen.add(low);
    const named = name === "" ? NAME_THE_HEADER
      : !HEADER_RE.test(name) ? HEADER_BAD
        : twice ? listedTwice(name)
          : OVERRIDE_HEADERS.has(low) ? otherMethod(name)
            : low === "host" ? HEADER_HOST
              : STRAZA_HEADERS.has(low) ? onlyStraza(name)
                : low === cred ? credentialTravels(name) : "";
    if (named) return { text: named, field: "name" };
    if (keepsMask(r)) return null;
    const value = r.hidden !== "" && r.value === "" ? TYPE_AGAIN : r.value === "" ? VALUE_MISSING : HEADER_VALUE_RE.test(r.value) ? "" : VALUE_BAD;
    return value ? { text: value, field: "value" } : null;
  });
}

// replaceTools answers a stored rest block with other tools, and its base
// address, its headers and every other member as they are.
export const replaceTools = (rest: RestBlock, tools: RestToolDoc[]): RestBlock => ({ ...rest, tools });

// editRestTools answers a copy of a stored server's document with
// replaceTools applied to its rest block and nothing else changed.
export function editRestTools(doc: ManifestDoc, tools: RestToolDoc[]): ManifestDoc {
  const out = JSON.parse(JSON.stringify(doc)) as ManifestDoc;
  const rt = out.straza?.runtime;
  if (rt?.rest) rt.rest = replaceTools(rt.rest as RestBlock, JSON.parse(JSON.stringify(tools)) as RestToolDoc[]);
  return out;
}

// sameValue says whether stored, a value of a stored document, equals
// other as a value: mappings by their members whatever their order, a
// member with no value as none, and lists by position. A stored text that
// holds a mask equals whatever other holds at its place, because Straza
// answered the stored value hidden, unless masked is false.
export function sameValue(stored: unknown, other: unknown, masked = true): boolean {
  if (masked && typeof stored === "string" && holdsMask(stored)) return true;
  if (Array.isArray(stored)) return Array.isArray(other) && other.length === stored.length && stored.every((v, i) => sameValue(v, other[i], masked));
  if (isMapping(stored)) {
    if (!isMapping(other)) return false;
    const keys = (m: Record<string, unknown>) => Object.keys(m).filter((k) => m[k] !== undefined);
    const mine = keys(stored);
    return mine.length === keys(other).length && mine.every((k) => other[k] !== undefined && Object.hasOwn(other, k) && sameValue(stored[k], other[k], masked));
  }
  return stored === other;
}

// hasFixed says whether a parameter holds a fixed value.
const hasFixed = (p: unknown): p is Record<string, unknown> => isMapping(p) && p.fixed !== undefined && p.fixed !== null;

// DATA_KEYS are the schema keywords whose value is data and not a schema,
// so a key const inside one is no fixed value.
const DATA_KEYS = new Set(["const", "default", "enum", "example", "examples"]);

type Place = (string | number)[];

// constsOf answers each const a body member's schema holds at any depth,
// with the keys and positions that lead to it.
function constsOf(schema: unknown, place: Place = []): { place: Place; value: unknown }[] {
  if (Array.isArray(schema)) return schema.flatMap((v, i) => constsOf(v, [...place, i]));
  if (!isMapping(schema)) return [];
  const here = Object.hasOwn(schema, "const") ? [{ place, value: schema.const }] : [];
  return [...here, ...Object.entries(schema).flatMap(([k, v]) => (DATA_KEYS.has(k) ? [] : constsOf(v, [...place, k])))];
}

// valueAt answers what v holds at place, or undefined.
const valueAt = (v: unknown, place: Place): unknown =>
  place.reduce<unknown>((x, k) => (typeof k === "number" ? (Array.isArray(x) ? x[k] : undefined) : isMapping(x) && Object.hasOwn(x, k) ? x[k] : undefined), v);

// keepsConst says a stored body member holds a const that the file's
// member of its name does not hold with the same value at the same place.
const keepsConst = (stored: unknown, file: unknown) => constsOf(stored).some(({ place, value }) => {
  const there = valueAt(file, place);
  return !(isMapping(there) && Object.hasOwn(there, "const") && sameValue(value, there.const, false));
});

// withDescriptionOf answers the file's entry with the stored entry's
// description, when the stored entry has one.
function withDescriptionOf(file: unknown, stored: unknown): unknown {
  if (!isMapping(file) || !isMapping(stored) || !Object.hasOwn(stored, "description")) return file;
  return { ...file, description: stored.description };
}

// FromFile is a stored tool with its request taken from a newer file, and
// the keys of the stored parameters and body members whose fixed values
// the update drops.
export type FromFile = { tool: RestToolDoc; dropped: string[] };

// fromFile answers the stored tool with the request, params and body of
// the file's tool and everything else as stored. A parameter with a fixed
// value stays exactly as stored where the file has its key travelling in
// the same place, and is dropped otherwise. A body member holding a const
// at any depth that the file's member does not hold alike stays exactly as
// stored while the file's body has the member, and is dropped otherwise.
// Every other parameter and body member both have takes the file's entry
// with the stored description. The maps are built with Object.fromEntries,
// so a key such as __proto__ stays a key.
export function fromFile(stored: RestToolDoc, file: RestToolDoc): FromFile {
  const mine: Record<string, unknown> = stored.params || {};
  const theirs: Record<string, unknown> = file.params || {};
  const params = file.params && Object.fromEntries(Object.entries(theirs).map(([k, f]) => {
    const s = Object.hasOwn(mine, k) ? mine[k] : undefined;
    return [k, hasFixed(s) && isMapping(f) && f.in === s.in ? s : withDescriptionOf(f, s)];
  }));
  const paramsDropped = Object.entries(mine).flatMap(([k, s]) => {
    const f = Object.hasOwn(theirs, k) ? theirs[k] : undefined;
    return hasFixed(s) && !(isMapping(f) && f.in === s.in) ? [k] : [];
  });
  const props = propertiesOf(file.body);
  const kept = propertiesOf(stored.body) || {};
  const member = (k: string, f: unknown) => {
    if (!Object.hasOwn(kept, k)) return f;
    return keepsConst(kept[k], f) ? kept[k] : withDescriptionOf(f, kept[k]);
  };
  const whole = isOneFile(file.body) && isOneFile(stored.body) ? (withDescriptionOf(file.body, stored.body) as RestToolDoc["body"]) : file.body;
  const body = props ? { ...file.body, properties: Object.fromEntries(Object.entries(props).map(([k, f]) => [k, member(k, f)])) } : whole;
  const bodyDropped = Object.entries(kept).flatMap(([k, s]) => (constsOf(s).length && !(props && Object.hasOwn(props, k)) ? [k] : []));
  const dropped = [...paramsDropped, ...bodyDropped];
  const tool: RestToolDoc = { ...stored, request: file.request, params: params as RestToolDoc["params"], body };
  if (!params) delete tool.params;
  if (!body) delete tool.body;
  return { tool, dropped };
}

// KeyChange is one parameter or body member that a newer file adds to a
// stored tool or removes from it: its key, where it travels, and for a
// removed one each fixed value the stored tool holds for it, which the
// update drops. An added one holds none. files are its limits when it takes
// a file.
export type KeyChange = { place: Member["place"]; name: string; where: string; change: "added" | "removed"; fixed: unknown[]; files?: FileLimit[] };

// keyChanges answers the keys file adds to stored, in the file's order,
// then the keys it removes, in the stored order. A key counts with the
// place it travels in, so a parameter that moves is removed from one place
// and added in the other. The fixed value of a parameter is its fixed, and
// those of a body member each const its schema holds at any depth. file
// may be the file's tool or the tool fromFile answers, which hold the same
// keys in the same places.
export function keyChanges(stored: RestToolDoc, file: RestToolDoc): KeyChange[] {
  const id = (m: Member) => JSON.stringify([m.place, m.name, m.where]);
  const was = membersOf(stored), now = membersOf(file);
  const before = new Set(was.map(id)), after = new Set(now.map(id));
  const params: Record<string, unknown> = stored.params || {};
  const props = propertiesOf(stored.body) || {};
  const fixedOf = (m: Member) => {
    if (m.place === "body") return Object.hasOwn(props, m.name) ? constsOf(props[m.name]).map((c) => c.value) : [];
    const p = Object.hasOwn(params, m.name) ? params[m.name] : undefined;
    return hasFixed(p) ? [p.fixed] : [];
  };
  return [
    ...now.filter((m) => !before.has(id(m))).map((m): KeyChange => ({ place: m.place, name: m.name, where: m.where, change: "added", fixed: [], ...(m.files && { files: m.files }) })),
    ...was.filter((m) => !after.has(id(m))).map((m): KeyChange => ({ place: m.place, name: m.name, where: m.where, change: "removed", fixed: fixedOf(m), ...(m.files && { files: m.files }) })),
  ];
}

// FileUpdate is what a newer file offers one stored tool it holds
// otherwise: the stored tool, the tool fromFile answers, the keys the
// file adds and removes, and the arguments the update turns into a file
// because Straza guessed it.
export type FileUpdate = { stored: RestToolDoc; tool: RestToolDoc; keys: KeyChange[]; guessed?: string[] };

// updateOf answers the update a file's tool offers a stored tool, or null
// when fromFile answers the stored tool again.
function updateOf(stored: RestToolDoc, file: ImportTool): FileUpdate | null {
  const { tool } = fromFile(stored, file.tool);
  if (sameValue(stored, tool)) return null;
  const guessed = (file.names?.[GUESSED] ?? []).filter((name) => {
    const at = (t: RestToolDoc) => filePlaces(t.body).filter((p) => p[p.length - 1] === name).map((p) => JSON.stringify(p));
    const had = at(stored);
    return at(tool).some((p) => !had.includes(p));
  });
  return { stored, tool, keys: keyChanges(stored, file.tool), ...(guessed.length && { guessed }) };
}

// GUESSED is the note of a tool with an argument that the reader of the
// file guessed to take a file.
const GUESSED = "file-guessed";

// filePlaces answers the path of names to each file that a body takes, and
// body for one that is a file itself. An item of a list has its list's path.
function filePlaces(body: unknown, at: string[] = []): string[][] {
  if (!isMapping(body)) return [];
  if (isOneFile(body)) return [at.length ? at : [IN_BODY]];
  return [...Object.entries(isMapping(body.properties) ? body.properties : {}).flatMap(([k, s]) => filePlaces(s, [...at, k])), ...filePlaces(body.items, at)];
}

// RestRows is what the Change tools sheet of a published server lists: the
// rows, the keys of the stored tools a newer file does not hold, what the
// admin ticked and edited, the update a newer file offers each stored tool
// it holds otherwise, and the keys of the stored tools the admin updated.
export type RestRows = { tools: ImportTool[]; notInFile: ReadonlySet<string>; selection: Selection; updates: ReadonlyMap<string, FileUpdate>; updated: ReadonlySet<string> };

const asRow = (tool: RestToolDoc): ImportTool => ({ tool, tags: [], notes: [] });

// updateRow is the row of a stored tool that a newer file changes, on its
// stored request or on the file's, with the note of a file that the update
// guesses on both, so the admin reads it before the switch.
const updateRow = (u: FileUpdate, on: boolean): ImportTool => ({ ...asRow(on ? u.tool : u.stored), ...(u.guessed && { notes: [GUESSED], names: { [GUESSED]: u.guessed } }) });
const requestOf = (tool: RestToolDoc) => requestWords(tool.request);

// storedRows answers the stored tools as the sheet opens on them: in the
// document's order, every one ticked, none edited.
export function storedRows(stored: RestToolDoc[]): RestRows {
  const tools = stored.map(asRow);
  return { tools, notInFile: new Set(), selection: { ticked: new Set(keysOf(tools)), edits: new Map() }, updates: new Map(), updated: new Set() };
}

// newerRows answers the rows after a newer file is read: the stored tools
// as stored, in the document's order, then the file's operations whose
// method and path no stored tool has, in the file's order. The stored
// tools come first, so each keeps its key, and with it the tick and the
// edits it had in was: a tool leaves the server only when the admin
// unticks it. An operation of the file keeps them by its key, from an
// earlier file, and starts unticked. A stored tool whose method and path
// the file holds, the first such operation, gets the update it offers. A
// stored tool the admin updated from an earlier file takes the update of
// this one, while it offers one.
export function newerRows(stored: RestToolDoc[], file: ImportTool[], was: RestRows): RestRows {
  const storedRequests = new Set(stored.map(requestOf));
  const fileTools = new Map<string, ImportTool>();
  for (const op of file) if (!fileTools.has(requestOf(op.tool))) fileTools.set(requestOf(op.tool), op);
  const tools = [...stored.map(asRow), ...file.filter((op) => !storedRequests.has(requestOf(op.tool)))];
  const keys = keysOf(tools);
  const notInFile = new Set(stored.flatMap((t, j) => (fileTools.has(requestOf(t)) ? [] : [keys[j]])));
  const updates = new Map<string, FileUpdate>();
  stored.forEach((t, j) => {
    const f = fileTools.get(requestOf(t));
    const u = f && updateOf(t, f);
    if (u) {
      updates.set(keys[j], u);
      tools[j] = updateRow(u, was.updated.has(keys[j]));
    }
  });
  const updated = new Set([...was.updated].filter((k) => updates.has(k)));
  return { tools, notInFile, selection: carried(was.selection, keys), updates, updated };
}

// withUpdate answers rows with the stored tool of key updated from the
// file, or with the update undone. A key with no update changes nothing.
export function withUpdate(rows: RestRows, key: string, on: boolean): RestRows {
  const u = rows.updates.get(key);
  if (!u) return rows;
  const tools = rows.tools.slice();
  tools[keysOf(tools).indexOf(key)] = updateRow(u, on);
  const updated = new Set(rows.updated);
  if (on) updated.add(key);
  else updated.delete(key);
  return { ...rows, tools, updated };
}

// The checks below each answer the sentence that stands under the field,
// or "" when the console has nothing to say. strazad's dry run in the
// Review step checks the whole manifest after them.

// ticksProblem checks how many tools are ticked.
export function ticksProblem(n: number): string {
  if (n === 0) return PICK_ONE;
  return n > MAX_TOOLS ? OVER_LIMIT : "";
}

// nameProblem checks a tool's name, and that clients see it whole after
// the server's name and two underscores.
export function nameProblem(name: string, server: string): string {
  if (!TOOL_NAME_RE.test(name)) return NAME_RULE;
  const served = server + "__" + name;
  return served.length > MAX_SERVED ? servedTooLong(served) : "";
}

export const descriptionProblem = (description: string) => (description.trim() === "" ? DESCRIBE : "");

// changesData says whether a method changes data whatever the API does, so
// a tool that sends it cannot be marked read. A POST may only read.
export const changesData = (method: string) => method === "PUT" || method === "PATCH" || method === "DELETE";

export const accessProblem = (method: string, access: string) => (access === "read" && changesData(method) ? READ_OFF : "");

export type ToolProblems = { name: string; description: string; access: string };

// toolProblems answers the sentence of each edited field of one tool. twin
// says another ticked tool has its name, which is said when the name
// itself is good.
export function toolProblems(tool: RestToolDoc, server: string, twin: boolean): ToolProblems {
  const name = nameProblem(tool.name, server) || (twin ? twinNamed(tool.name) : "");
  return { name, description: descriptionProblem(tool.description), access: accessProblem(tool.request.method, tool.access) };
}

// twinNames answers the names that two or more ticked tools have, with
// their edits. Names differ by case, as strazad compares them.
export function twinNames(tools: ImportTool[], s: Selection): Set<string> {
  const seen = new Set<string>(), twins = new Set<string>();
  for (const t of tickedTools(tools, s)) {
    if (seen.has(t.name)) twins.add(t.name);
    seen.add(t.name);
  }
  return twins;
}

// toolsReady says whether the Tools step may go on: a count of ticked
// tools the server takes, and no sentence in the row of one of them.
export function toolsReady(tools: ImportTool[], s: Selection, server: string): boolean {
  const out = tickedTools(tools, s);
  if (ticksProblem(out.length)) return false;
  const twins = twinNames(tools, s);
  const keys = keysOf(tools);
  if (tools.some((t, i) => s.ticked.has(keys[i]) && addressProblem(addressFrom(t.tool, tools, s)))) return false;
  return out.every((t) => {
    const p = toolProblems(t, server, twins.has(t.name));
    return !p.name && !p.description && !p.access;
  });
}

// baseProblem checks a base address on its text, as strazad reads it, so
// the browser's own parse, which rewrites a host such as 127.1, has no say.
// strazad takes http only on a loopback host. An address none of the
// sentences fits, such as https:// with no host, is left to its verdict.
export function baseProblem(url: string): string {
  if (url === "") return BASE_EMPTY;
  const m = /^([A-Za-z][A-Za-z0-9+.-]*):(.*)$/s.exec(url);
  if (!m) return BASE_HTTPS;
  const scheme = m[1].toLowerCase(), rest = m[2];
  const authority = rest.startsWith("//") ? rest.slice(2).split(/[/?#]/)[0] : "";
  if (scheme !== "https" && !(scheme === "http" && loopback(hostOf(authority)))) return BASE_HTTPS;
  return authority.includes("@") || /[?#]/.test(rest) ? BASE_PARTS : "";
}

// hostOf answers the host of an authority in lower case: after the last @,
// without the port, and in brackets for an IPv6 address.
function hostOf(authority: string): string {
  const host = authority.slice(authority.lastIndexOf("@") + 1).toLowerCase();
  if (host.startsWith("[")) return host.slice(0, host.indexOf("]") + 1);
  return host.split(":")[0];
}

// loopback is loopbackHost of internal/manager/git.go: localhost, [::1], or
// a dotted IPv4 address of 127.0.0.0/8 in the form Go's ParseIP takes.
function loopback(host: string): boolean {
  if (host === "localhost" || host === "[::1]") return true;
  const parts = host.split(".");
  return parts.length === 4 && parts[0] === "127" && parts.every((p) => /^(0|[1-9][0-9]{0,2})$/.test(p) && Number(p) <= 255);
}

// headerProblem checks the name of the header the shared secret travels
// in, comparing names without case. The secret may travel in
// Authorization, Proxy-Authorization or Cookie, which strazad takes for it.
export function headerProblem(raw: string): string {
  const name = raw.trim();
  if (name === "") return headerMissing("static");
  if (!HEADER_RE.test(name)) return HEADER_BAD;
  const low = name.toLowerCase();
  if (low === "host") return HEADER_HOST;
  if (FRAMING_HEADERS.has(low)) return headerFrames(name);
  return OVERRIDE_HEADERS.has(low) ? headerOverrides(name) : "";
}
