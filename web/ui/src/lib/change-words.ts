// The sentences of the Change sheets on a server's Overview: the titles,
// what publishing does, the server's check, and the result of a publish. The
// field words come from server-words, so a sheet and the card it changes
// name a fact the same way.
import type { ManifestDoc, SecretRow } from "./api";
import { callerKind, restNamesNew, restNewOut, restRemoves } from "./manifest-edit";
import { proofOf, signsItself } from "./rest-wizard-words";

// Which is the sheet: one per Overview card, and the Change tools sheet of
// a REST API server, whose Connection sheet changes its base address.
type Which = "connection" | "credential" | "settings" | "tools";

export const SHEET_TITLE: Record<Which, string> = {
  connection: "Change how Straza reaches ",
  credential: "Change server authentication of ",
  settings: "Change tools and limits of ",
  tools: "Change tools of ",
};

export const SHEET_SUB: Partial<Record<Which, string>> = {
  credential: "Set secrets on the Server authentication card.",
};

export const NAME_LOCKED = "Roles, policies, secrets and the audit chain use this name. For a new name, add a server.";
export const ARGS_HINT = "Space-separated.";
export const ENV_HINT = "Plain configuration only. A secret goes on the Server authentication card, where it is encrypted.";
export const ENV_NAMELESS = "A variable has no name. Name it, or remove its row.";
export const ENV_LOCKED = " comes from the stored secret, encrypted. Change it on the Server authentication card.";
export const TO_ENV = "Name the variable the process reads the secret from.";
export const TO_HEADER = "Pick the header the secret travels in.";
export const keepAsWritten = (name: string, template: string) => "Keep as written: " + name + " with " + template;
export const PICK_NONE = "Pick at least one tool, or expose all tools.";
export const keptWords = (kept: string[]) => "Patterns kept as written: " + kept.join(", ") + ".";
export const noToolsYet = (name: string) => "Straza has no tool list for " + name + " right now, so there is nothing to pick. Recheck the server, or expose all tools.";
export const RPS_MISS = "Type a number of calls per second above zero, or leave it empty for no limit.";
export const remoteDefault = (rps: number | null) => (rps ? "the default of " + rps : "the default");
export const remoteRpsMiss = (rps: number | null) => "Type a number of calls per second above zero, or leave it empty for " + remoteDefault(rps) + ".";
export const serverWide = (seconds: number | null) => (seconds ? "the server-wide " + seconds + " s" : "the server-wide default");
export const timeoutMiss = (seconds: number | null) => "Type whole seconds above zero, or leave it empty for " + serverWide(seconds) + ".";
export const NO_MANIFEST = "The published manifest of this server could not be read, so there is nothing to change here. Recheck the server, then open this again.";
export const OFFERED_SHORT = "The server is not running, so only the tools Straza already knows show here.";
export const coveredWords = (tool: string, pattern: string) => tool + " is covered by the pattern " + pattern + ", which is kept as written.";

// The sheet reads the installed manifest from the server as it opens, so
// an edit never starts from a copy the page holds from before the last
// save. Until that read lands there are no fields, and a read that did not
// land says what failed, why, and what to do next.
export const reading = (name: string) => "Reading the published manifest of " + name + ".";
const READ_FAILED = "The published manifest could not be read, so there is nothing to change yet. ";
export const READ_UNREACHABLE = READ_FAILED + "Straza did not answer. Close this, check that it is running, then reload the page and try again.";
export const readRefused = (sentence: string) => READ_FAILED + "Straza said: " + bare(sentence) + ". Close this, reload the page, then try again.";
export const gone = (name: string) => name + " is not in the servers list any more, so there is nothing to change. Close this and reload the page.";

// The shared-secret line of the agents picker, in place of the Add
// wizard's, which speaks of storing the secret during the install.
export const SHARED_LINE: Record<string, string> = {
  token: "Only agents fall back to it.",
  oauth: "Only agents fall back to the stored secret.",
};

export const NOTHING_YET = "Nothing edited yet.";
export const NOTHING_TO_SAVE = "Change a field first.";
// DRY_CHIP is the state of the server's check as the chip beside "What
// changes" says it, and DRY_UNREACHABLE the help beside the chip not
// checked. TOOL_CHANGED marks a tool that keeps its name and changes
// otherwise, beside its name in the table.
export const DRY_CHIP = { pending: "checking", ok: "accepted", refused: "refused", unreachable: "not checked" };
export const DRY_UNREACHABLE = "Straza is unreachable, so the change is not checked here. Saving will say.";
export const TOOL_CHANGED = "changed";

const bare = (s: string) => s.trim().replace(/\.$/, "");

const KEPT = "Access rows and stored secrets stay as they are.";
// RELOAD_REST is what a publish does to a REST API server, which has no
// process and no connection to open again.
const RELOAD_REST = "Straza loads the server again from the new document and sends no request to the API.";
// LEFT_OUT is what a tool that leaves the server's list does. It is true
// of a tool a REST API server's document drops, which no exposure brings
// back, so only the Settings sheet adds what an exposure does.
const LEFT_OUT = "Tools you leave out leave every session's list at once.";
// REACH_NEW_NAME is what an added or renamed tool of a REST API server
// does: an access row stores names or a pattern, so it reaches the tool
// only when it covers the new name.
const REACH_NEW_NAME = "A role reaches an added or renamed tool only when its access covers the new name.";
// exposesSome is what an added or renamed tool of a REST API server does
// when the server's exposure lets through only some of its tools and none
// of its entries admits the new name.
const exposesSome = (name: string) => name + " exposes only some of its tools. An added or renamed tool stays out until the Tools exposed setting names it.";
const readsShared = (kind: string, agents: string) => kind === "static" || kind === "service_token" || (callerKind(kind) && agents === "shared");

// A call of a server with one shared secret and no secret for it is
// refused, on every runtime kind. A role's own secret serves that role's
// calls only.
const EVERY_CALL = "Every call carries the one shared secret from now on.";
const REFUSED_UNTIL = "Calls are refused until a shared secret is set on the Server authentication card.";
// EVERY_CALL_BUT stands for EVERY_CALL when a role holds a secret of its
// own, which strazad sends for that role's calls before the shared one.
const EVERY_CALL_BUT = "Calls carry the shared secret from now on. Roles with their own secret keep using it.";
// OTHER_KIND_SHARED stands for both when the stored shared secret was saved
// for another credential type than the one the change reads, and
// OTHER_KIND_ROLES for EVERY_CALL_BUT when a role's own secret was.
const OTHER_KIND_SHARED = "Calls are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type.";
const ROLE_OTHER = "Calls of a role whose own secret was saved for the other credential type are refused until that secret is stored again.";
const OTHER_KIND_ROLES = "Calls carry the shared secret from now on. " + ROLE_OTHER;
// agentRolesOther is what the agents of roles whose own secret was saved
// for the other credential type meet, the names joined with commas and
// "and" before the last, or "" for no role.
const agentRolesOther = (roles: string[]) => (roles.length === 0 ? ""
  : roles.length === 1 ? " Agents in " + roles[0] + " are refused until its secret is stored again on the Server authentication card. It was saved for the other credential type."
    : " Agents in " + roles.slice(0, -1).join(", ") + " and " + roles[roles.length - 1] + " are refused until their secrets are stored again on the Server authentication card. They were saved for the other credential type.");
// GETS is what a change to a server's own token does when Straza asks a
// token address for it, and SIGNS when Straza signs it. ownRefused is what
// the change says when the secret the token is got with is not stored.
const GETS = "Straza gets a token at the token address and adds it to every call from now on.";
const SIGNS = "Straza signs a token itself and adds it to every call from now on.";
const ownRefused = (what: string) => "Calls are refused until the " + what + " is stored on the Server authentication card.";
// ROLE_UNUSED is said when a server comes to sign its own tokens, which it
// does with its own key only, and a role's own secret is stored.
const ROLE_UNUSED = "A role's own secret stays, unused. Remove it on the Server authentication card.";
// sharedStored is the server's own secret, as the Server authentication
// card finds it among the stored rows.
const sharedStored = (r: SecretRow) => r.scope === "app" || !r.role;
// savedOther tells a row saved for another type than kind reads: a server's
// own token reads a row saved for service_token, every other kind one
// saved to be sent as it is. A row that names no type is never one.
const savedOther = (kind: string) => (r: SecretRow) => !!r.kind && r.kind !== (kind === "service_token" ? "service_token" : "static");

// secrets are the server's stored secrets as the sheet read them, and null
// or absent when they were not read.
type When = { name: string; paused: boolean; which: Which; before: ManifestDoc; after: ManifestDoc; changed: boolean; secrets?: SecretRow[] | null };

// whenWords is "When you publish": one paragraph per thing Straza does, the
// restart and reconnect left out while the server is paused, a REST API
// server's reload in their place, and on the Connection sheet last what
// stays as it is. A change to one shared secret says what the stored
// secrets make of it: calls carry the shared secret when it is stored, and
// are refused when it was saved for the other credential type or when none
// is stored. A role's own secret, and the secret agents fall back to, saved
// for the other type refuse in the same way. With only a role's own
// secrets, or secrets not read, none is said. A change to a server's own
// token says that Straza gets or signs it, that calls are refused until the
// secret or the key is stored, and that a role's own secret is unused on a
// server that signs. On a REST API server's tools sheet, a tool removed
// leaves the lists, a tool added or renamed says which roles reach it, and
// one that a narrowed exposure does not admit stays out. It is empty before
// an edit.
export function whenWords({ name, paused, which, before, after, changed, secrets }: When): string[] {
  if (!changed) return [];
  const p: string[] = [];
  const ra = before.straza?.runtime?.kind || "remote";
  const rb = after.straza?.runtime?.kind || "remote";
  const rest = ra === "rest" && rb === "rest";
  if (paused) p.push(name + " stays paused. Enable " + (rb === "rest" ? "loads" : "starts") + " it with this change.");
  if (which === "connection" && !paused) {
    if (rest) p.push(RELOAD_REST);
    else if (ra !== rb) p.push("Straza stops the old runtime, starts the new one and reads the tools again.");
    else if (rb === "remote") p.push("Straza closes its connections to the old address, connects to the new one and reads the tools again.");
    else if (rb === "oci") p.push("Straza stops the container, starts one from the new image and reads the tools again.");
    else p.push("Straza stops the process, starts it with the new command and reads the tools again.");
    if (!rest) p.push("A call in flight gets an error and can be retried.");
  }
  if (which === "credential") {
    const ca = before.straza?.credential;
    const cb = after.straza?.credential;
    const ka = ca?.kind || "none";
    const kb = cb?.kind || "none";
    const aa = ca?.agents || "own";
    const ab = cb?.agents || "own";
    const other = savedOther(kb);
    // proof is how a server's own token is got after the change, takes the
    // secret it is got with, and gets the sentence of a grant the console
    // knows.
    const proof = proofOf(cb?.serviceToken?.grant);
    const signs = signsItself(cb?.serviceToken?.grant);
    const takes = proof.takes.label.toLowerCase();
    const gets = proof.tokenAddress === undefined ? [] : [signs ? SIGNS : GETS];
    if (kb !== ka) {
      if (kb === "token") p.push("Each person's calls carry their own token from now on, and a person without one is refused until they paste it under MCP servers on their self-service page.");
      if (kb === "oauth") p.push("Each person's calls carry their own sign-in from now on, and a person who has not signed in is refused until they do.");
      if (kb === "none") p.push(rest ? "Calls run without a credential from now on." : "Calls and health checks run without a credential from now on.");
      if (kb === "static" && secrets?.some(sharedStored)) {
        const roles = secrets.filter((r) => !sharedStored(r));
        p.push(secrets.some((r) => sharedStored(r) && other(r)) ? OTHER_KIND_SHARED
          : roles.some(other) ? OTHER_KIND_ROLES : roles.length > 0 ? EVERY_CALL_BUT : EVERY_CALL);
      } else if (kb === "static" && secrets?.length === 0) p.push(REFUSED_UNTIL);
      if (kb === "service_token") {
        p.push(...gets);
        if (secrets?.some((r) => sharedStored(r) && other(r))) p.push(ownRefused(takes) + " The stored secret was saved for the other credential type.");
        else if (secrets && !secrets.some((r) => sharedStored(r) || (!signs && r.kind === "service_token"))) p.push(ownRefused(takes));
        else if (!signs && secrets?.some(sharedStored) && secrets.some((r) => !sharedStored(r) && other(r))) p.push(ROLE_OTHER);
      }
    } else if (kb === "service_token" && ca?.serviceToken?.grant !== cb?.serviceToken?.grant) {
      const was = proofOf(ca?.serviceToken?.grant);
      if (was.tokenAddress !== proof.tokenAddress) p.push(...gets);
      // A key stored to sign the token request signs the server's own
      // tokens too. In every other change of the grant the stored value may
      // not fit.
      const serves = signs && was.takes.label === proof.takes.label && (!secrets || secrets.some((r) => sharedStored(r) && !other(r)));
      if (!serves) p.push(ownRefused(takes));
    } else if (signs && cb?.serviceToken?.keyId && cb.serviceToken.keyId !== ca?.serviceToken?.keyId) {
      // The stored key signs under the new key id at once, and the API finds
      // that the two do not belong together.
      p.push(ownRefused(takes + " of the new key id"));
    }
    if (signs && !(ka === kb && signsItself(ca?.serviceToken?.grant)) && secrets?.some((r) => !sharedStored(r))) p.push(ROLE_UNUSED);
    // Said unless the list was read and holds no shared secret.
    if (readsShared(ka, aa) && !readsShared(kb, ab) && (!secrets || secrets.some(sharedStored))) p.push("The stored shared secret stays, unused. Remove it on the Server authentication card.");
    if (callerKind(kb) && ab === "shared" && !(callerKind(ka) && aa === "shared")) {
      const what = kb === "token" ? "token" : "sign-in";
      p.push(secrets?.some((r) => sharedStored(r) && other(r))
        ? "Agents with no " + what + " of their own are refused until the shared secret is stored again on the Server authentication card. The stored one was saved for the other credential type."
        : "Agents with no " + what + " of their own run on this server's shared secret. People never fall back to it."
          + agentRolesOther((secrets || []).filter((r) => !sharedStored(r) && other(r)).map((r) => r.role)));
    }
  }
  if (which === "settings") {
    if (!paused) p.push(rest ? RELOAD_REST : "Straza reconnects to the server.");
    const ta = before.straza?.exposure?.tools;
    const tb = after.straza?.exposure?.tools;
    if (JSON.stringify(ta) !== JSON.stringify(tb) && tb && !tb.includes("*")) {
      p.push(LEFT_OUT + " Access rows that name them stay and reach nothing until you expose them again.");
    }
  }
  if (which === "tools") {
    if (!paused) p.push(RELOAD_REST);
    if (restRemoves(before, after)) p.push(LEFT_OUT);
    if (restNamesNew(before, after)) p.push(REACH_NEW_NAME);
    if (restNewOut(before, after)) p.push(exposesSome(name));
  }
  if (which === "connection") p.push(KEPT);
  return p;
}

// pausedWords is the toast after a paused server's change is published:
// the server keeps it and stays paused. Enable loads a REST API server of
// the runtime kind and starts every other.
export const pausedWords = (name: string, kind: string) => name + " keeps the new settings and stays paused. Enable " + (kind === "rest" ? "loads" : "starts") + " it with them.";
