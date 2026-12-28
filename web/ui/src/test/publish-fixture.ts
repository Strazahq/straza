// Drafts as the publish dialog meets them, for the suites of the draft page
// and of its dialog: four packages of a store server each, with the two
// roles it owns and the policy of one of them, and small drafts whose lines
// the dialog merges, or must not merge. The documents under packages/ are
// real ones with their names changed, and the lines are the ones strazad
// answers for them. The risk keys are plain labels, not hashes.
import ascApp from "./packages/asc/app.yaml?raw";
import ascRead from "./packages/asc/role-read.yaml?raw";
import ascRelease from "./packages/asc/role-release.yaml?raw";
import ascAccess from "./packages/asc/release-access.yaml?raw";
import playApp from "./packages/play/app.yaml?raw";
import playRead from "./packages/play/role-read.yaml?raw";
import playRelease from "./packages/play/role-release.yaml?raw";
import playAccess from "./packages/play/release-access.yaml?raw";
import type { DraftDetail, DraftFinding, DraftGain, DraftItem, DraftVerdict } from "@/lib/api";
import { ALICE } from "./drafts-fixture";

const DOCS = {
  asc: { app: ascApp, read: ascRead, release: ascRelease, access: ascAccess },
  play: { app: playApp, read: playRead, release: playRelease, access: playAccess },
};
export type Store = keyof typeof DOCS;

export const PLAY_HOST = "androidpublisher.googleapis.com";
export const GOOGLE_TOKEN_HOST = "oauth2.googleapis.com";
export const APPLE_HOST = "api.appstoreconnect.apple.com";
export const ACCOUNT_PLACEHOLDER = "REPLACE-WITH-THE-SERVICE-ACCOUNT@PROJECT.iam.gserviceaccount.com";
export const KEY_PLACEHOLDER = "REPLACE-WITH-THE-KEY-ID";
export const ACCOUNT = "publisher@example-project.iam.gserviceaccount.com";
export const OTHER_ACCOUNT = "reports@example-project.iam.gserviceaccount.com";

// keyFile is the text of a key file as Google hands it out, with words in
// place of the key itself.
export const keyFile = (email: string) => JSON.stringify({ type: "service_account", private_key: "words in place of a key", client_email: email });

const risk = (key: string, code: string, object: string, sentence: string, over: Partial<DraftFinding> = {}): DraftFinding =>
  ({ code, class: "risk", ack: "tick", group: code, object, key, sentence, ...over });
const typed = (text: string): Partial<DraftFinding> => ({ ack: "typed", typed: text });

// credentialLine, newHostLine and the rest are strazad's lines about an
// address, word for word.
export const credentialLine = (name: string, host: string, what = name + "'s own token", kind = "service_token"): DraftFinding =>
  risk(name + "-credential", "server.credential-host", "App/" + name, "Straza will send " + what + " to " + host + ", a host " + name + " has not used before.", { ...typed(host), after: kind + " " + host });
export const newHostLine = (name: string, host: string): DraftFinding =>
  risk(name + "-host", "server.new-host", "App/" + name, name + " will be reached at " + host + ", a host no server uses today.", { after: host + "/" });
const tokenLines = (name: string, host: string): DraftFinding[] => [
  risk(name + "-assertion", "server.token-credential-host", "App/" + name, "Straza will send an assertion signed with " + name + "'s secret to " + host + ", the token address, a host " + name + " has not used before.", { ...typed(host), after: "assertion " + host }),
  risk(name + "-token-host", "server.token-new-host", "App/" + name, "The token address of " + name + " is at " + host + ", a host no server uses today.", { after: host + "/token" }),
];
export const signedLine = (name: string, host: string, keyID: string): DraftFinding =>
  risk(name + "-signed/" + keyID, "server.token-signed", "App/" + name, "Straza will sign its own tokens for " + name + " with the stored private key and send them to " + host + ", which it does not do today.", {
    after: "self_signed " + host + (keyID ? ", key ID " + keyID : "") + ", subject user, audience appstoreconnect-v1",
  });
export const filesLine = (name: string, sentence: string, files: DraftFinding["files"], over: Partial<DraftFinding> = {}): DraftFinding =>
  risk(name + "-files", "server.sends-files", "App/" + name, sentence, { files, ...over });

const PLAY_FILES = [
  { tool: "bundle_upload", types: ["application/zip"], max_bytes: 200_000_000 },
  { tool: "image_upload", types: ["image/png", "image/jpeg"], max_bytes: 15_728_640 },
];
const APPLE_FILES = [{ tool: "upload_send", types: ["image/png", "image/jpeg", "application/pdf", "application/zip"], max_bytes: 20_000_000 }];

// secretLine is the warning of a server whose secret nobody stored yet.
export const secretLine = (name: string): DraftFinding => ({
  code: "ready.secret-missing", class: "warning", object: "App/" + name, key: name + "-secret",
  sentence: name + " has no secret yet. Every call fails until one is stored.", fix: "After publishing, run strazactl apps secret set " + name + ".",
});

// risksOf are the lines of a store's draft in strazad's order. keyID is the
// key id its document holds, which one line's after words name.
export function risksOf(store: Store, name: string, keyID = KEY_PLACEHOLDER): DraftFinding[] {
  if (store === "play") {
    return [
      credentialLine(name, PLAY_HOST), newHostLine(name, PLAY_HOST), ...tokenLines(name, GOOGLE_TOKEN_HOST),
      filesLine(name, "2 tools send files from the agent's machine to " + PLAY_HOST + ".", PLAY_FILES),
    ];
  }
  return [
    credentialLine(name, APPLE_HOST), newHostLine(name, APPLE_HOST), signedLine(name, APPLE_HOST, keyID),
    filesLine(name, "The tool upload_send sends files from the agent's machine to an upload address at any host below blobstore.apple.com or any host below object-storage.apple.com. Straza takes only an address that asset_image_reserve, iap_picture_reserve or review_attachment_reserve answered, and sends no credential there.", APPLE_FILES),
  ];
}

const gain = (role: string, server: string, tool: string): DraftGain => ({ role, server, tool, holders_count: 0, before: "not-reachable", after: "runs" });

export const draftOf = (id: string, title: string, items: DraftItem[], over: Partial<DraftDetail["draft"]> = {}): DraftDetail["draft"] => ({
  id, revision: 1, state: "open", door: "console", authors: [ALICE], items, title, created_at: "2026-12-27T08:00:00Z", updated_at: "2026-12-27T08:00:00Z", ...over,
});
export const verdictOf = (id: string, v: Partial<DraftVerdict>): DraftVerdict => ({
  draft: id, revision: 1, snapshot: "1188e760aa00", checked_at: "2026-12-27T08:00:10Z", refused: [], risks: [], warnings: [], unchecked: [], passed: [], info: [], gains: [], needs: [],
  risk_digest: "digest of " + (v.risks || []).map((f) => f.key).join(" and "), ...v,
});
export const detailOf = (draft: DraftDetail["draft"], verdict: Partial<DraftVerdict>, over: Partial<DraftDetail> = {}): DraftDetail => ({
  draft, verdict: verdictOf(draft.id, verdict), revisions: [{ revision: 1, author: draft.authors[0], door: draft.door, created_at: draft.created_at }], live: {}, may_publish: true, ...over,
});

// packageDetail is the draft of one store's server, named after the store
// and who.
export function packageDetail(store: Store, who: string): DraftDetail {
  const name = store + "-" + who;
  const named = (text: string) => text.replaceAll("alpha", who);
  const docs = DOCS[store];
  const items: DraftItem[] = [
    { kind: "App", name, op: "put", doc: named(docs.app), existed: false },
    { kind: "Role", name: name + "-read", op: "put", doc: named(docs.read), existed: false },
    { kind: "Role", name: name + "-release", op: "put", doc: named(docs.release), existed: false },
    { kind: "PolicySet", name: name + "-release-access", op: "put", doc: named(docs.access), existed: false },
  ];
  return detailOf(draftOf(store === "play" ? "548" : "547", "Add server " + name + ", 2 roles and 1 policy set", items), {
    risks: risksOf(store, name), warnings: [secretLine(name)],
    gains: [gain(name + "-read", name, "app_get"), gain(name + "-release", name, "app_get")],
  });
}

// PACKAGES are the four packages, by the name of their server.
export const PACKAGES: [name: string, store: Store, detail: DraftDetail][] = [
  ["asc-alpha", "asc", packageDetail("asc", "alpha")],
  ["play-alpha", "play", packageDetail("play", "alpha")],
  ["asc-beta", "asc", packageDetail("asc", "beta")],
  ["play-beta", "play", packageDetail("play", "beta")],
];

// restApp is a small REST API server's document with the credential given,
// at the base address given.
export const restApp = (name: string, baseUrl: string, credential?: object, over: object = {}) =>
  JSON.stringify({ apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name }, straza: { runtime: { kind: "rest", rest: { baseUrl, tools: [], ...over } }, ...(credential ? { credential } : {}) } });
export const remoteApp = (name: string, url: string, credential?: object) =>
  JSON.stringify({ apiVersion: "straza.dev/v1beta1", kind: "App", metadata: { name }, straza: { runtime: { kind: "remote", remote: { url } }, ...(credential ? { credential } : {}) } });

export const appItem = (name: string, doc: string, existed = false): DraftItem => ({ kind: "App", name, op: "put", doc, existed });

// TWO_SERVERS is a draft of the servers desk and shelf, which send their
// tokens to one host.
export const TWO_SERVERS: DraftDetail = detailOf(
  draftOf("60", "Add servers desk and shelf", [
    appItem("desk", remoteApp("desk", "https://api.example.com/desk", { kind: "static" })),
    appItem("shelf", remoteApp("shelf", "https://api.example.com/shelf", { kind: "token", agents: "own" })),
  ]),
  {
    risks: [
      credentialLine("desk", "api.example.com", "desk's secret", "static"), newHostLine("desk", "api.example.com"),
      credentialLine("shelf", "api.example.com", "every caller's own token", "token"), newHostLine("shelf", "api.example.com"),
    ],
    warnings: [secretLine("desk")],
  },
);
