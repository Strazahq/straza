import { ApiError } from "@/lib/api";

// The answer of a secret or connection route whose change landed while the
// Straza server could not load it, and a 503 of the same routes that
// stored nothing.
export const STORED_SAID =
  "The change was stored, but this Straza server could not load it, because its database did not answer. " +
  "Straza tries again on its own, and until then a call that needs the credential can be refused. Do not send it again.";
export const OUTAGE_SAID = "Straza is temporarily unavailable. Try again in a moment";
export const storedError = () => new ApiError(STORED_SAID, 503, false, 0, { error: STORED_SAID, code: "stored_not_loaded", correlation_id: "c-1" });
export const outageError = () => new ApiError(OUTAGE_SAID, 503, false, 2, { error: OUTAGE_SAID, code: "service_unavailable", correlation_id: "c-2" });
