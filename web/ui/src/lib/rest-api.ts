// The OpenAPI import route of the admin API, which reads the operations of
// one OpenAPI file as the tools of a REST API server. It stores nothing.
import { ApiError, request } from "./api";
import type { OpenAPIImport } from "./rest-model";
import { OPENAPI_TOO_LARGE } from "./rest-words";

// OPENAPI_MAX_BYTES is the most bytes of a file the route reads,
// maxOpenAPIBody in internal/server/api_apps_openapi.go.
export const OPENAPI_MAX_BYTES = 1 << 20;

// The route reads a large file for several seconds, so a read waits longer
// than the console's usual 10 seconds.
const IMPORT_TIMEOUT_MS = 30000;

// importOpenAPI posts the file under the server name, "" for the name the
// file's title gives, and answers what the route reads from it. A file read
// as bytes goes out byte for byte, and one typed as text as its UTF-8. A
// file over 1 MiB is refused here with the route's own 413 sentence, before
// a byte of it is sent. A refusal of the route, a 413, 422 or 429, throws
// its sentence as it is.
export async function importOpenAPI(name: string, file: string | ArrayBuffer): Promise<OpenAPIImport> {
  const size = typeof file === "string" ? new TextEncoder().encode(file).byteLength : file.byteLength;
  if (size > OPENAPI_MAX_BYTES) throw new ApiError(OPENAPI_TOO_LARGE, 413);
  return request<OpenAPIImport>("POST", "/v1/admin/apps/import/openapi?name=" + encodeURIComponent(name), file, { yaml: true, timeoutMs: IMPORT_TIMEOUT_MS });
}
