// The Add MCP server wizard's validation: one zod schema over the whole
// Form, every rule that reads another answer in superRefine, and the
// fields each step checks, in the order the step draws them. The messages
// are the approved sentences; each says what is missing and how to fix it.
// zod/mini: the same schemas as the classic build in functional form,
// tree-shaken to what this file calls (about 5 KB gzipped instead of 25).
import * as z from "zod/mini";
import type { FieldPath } from "react-hook-form";
import { type Form, NAME_RE, NAME_RULE, needsSecret, sentFor } from "@/lib/manifest";
import { baseProblem, headerProblem } from "@/lib/rest-model";
import { PROOF_SECRET, clientIdProblem, scopesProblem, tokenUrlProblem } from "@/lib/rest-wizard-words";
import { headerMissing } from "@/lib/rest-words";

export const MISSING = {
  name: "Name the server. " + NAME_RULE,
  imported: "Paste the registry's server.json and click Convert. To type the address yourself, click Import a registry record again.",
  url: "Say where Straza reaches it: an http or https address.",
  scheme: "The address must start with http:// or https://.",
  exec: "Say which executable Straza starts, as an absolute path on the strazad host.",
  image: "Name the image Straza runs.",
  secret: "Type the secret the server expects. Straza stores it encrypted after you publish.",
  envName: "Name the environment variable the process reads the secret from.",
  provider: "Pick the identity provider people sign in through.",
};

const text = z.string();

export const formSchema = z
  .object({
    name: text, desc: text, mode: text, runtime: text, url: text, base: text, exec: text, args: text, image: text,
    imported: z.custom<Form["imported"]>(),
    cred: text, agents: text, secret: text, sentAs: text, headerName: text, envName: text, provider: text, scopes: text,
    grant: text, tokenUrl: text, clientId: text, tokenScopes: text,
  })
  .check(z.superRefine((f, ctx) => {
    const say = (path: keyof Form, message: string) => ctx.addIssue({ code: "custom", path: [path], message });
    const name = f.name.trim();
    if (!name) say("name", MISSING.name);
    else if (!NAME_RE.test(name)) say("name", NAME_RULE);
    // The import box is open until its record is converted, and the
    // conversion opens the way it read, so an open import box always
    // means a paste that is not converted yet.
    if (f.mode === "import") say("mode", MISSING.imported);
    else if (f.runtime === "remote") {
      const url = f.url.trim();
      if (!url) say("url", MISSING.url);
      else if (!/^https?:\/\//i.test(url)) say("url", MISSING.scheme);
    } else if (f.runtime === "command" && !f.exec.trim()) say("exec", MISSING.exec);
    else if (f.runtime === "oci" && !f.image.trim()) say("image", MISSING.image);
    else if (f.runtime === "rest") {
      const base = baseProblem(f.base.trim());
      if (base) say("base", base);
    }
    // A server's own token asks for the secret its proof names.
    const own = f.cred === "service_token";
    if (needsSecret(f) && !f.secret) say("secret", own ? (f.grant === "assertion" ? PROOF_SECRET.assertion : PROOF_SECRET.secret).empty : MISSING.secret);
    if (own) {
      const url = tokenUrlProblem(f.tokenUrl);
      const client = clientIdProblem(f.clientId);
      const scopes = scopesProblem(f.tokenScopes);
      if (url) say("tokenUrl", url);
      if (client) say("clientId", client);
      if (scopes) say("tokenScopes", scopes);
    }
    if (f.cred === "static" || f.cred === "token") {
      const sent = sentFor(f);
      if (sent === "env" && !f.envName.trim()) say("envName", MISSING.envName);
      // A REST API server checks the name as strazad does, since Straza
      // itself sends the request with that header.
      const header = f.runtime === "rest" ? headerProblem(f.headerName) : f.headerName.trim() ? "" : headerMissing(f.cred);
      if (sent === "header" && header) say("headerName", header);
    }
    if (f.cred === "oauth" && !f.provider) say("provider", MISSING.provider);
  }));

export type Step = "server" | "tools" | "credential" | "review" | "check";

// stepsOf lists the steps of a way in order: a REST API server ticks its
// tools in a step of their own after Server.
export const stepsOf = (runtime: string): Step[] =>
  runtime === "rest" ? ["server", "tools", "credential", "review", "check"] : ["server", "credential", "review", "check"];

// stepFields lists what a step's primary checks, first drawn first, so the
// first invalid one is the one the click focuses. A token server draws its
// header before the shared secret; a static server the other way round. A
// server's own token draws its block, then its secret.
export function stepFields(step: Step, f: Form): FieldPath<Form>[] {
  if (step === "server") return ["mode", "url", "exec", "image", "base", "name"];
  if (step !== "credential") return [];
  if (f.cred === "service_token") return ["tokenUrl", "clientId", "tokenScopes", "secret"];
  return f.cred === "token" ? ["headerName", "secret"] : ["secret", "headerName", "envName", "provider"];
}
