import { describe, expect, it } from "vitest";
import vectors from "../../../../pkg/api/testdata/approver-device-v1.json";
import { deviceCode } from "./device-code";

// The keys and codes are the vectors that strazad and the approver app read
// too, so the browser that waits shows the code that the app works out.
describe("the code of a new device", () => {
  it.each(vectors.keys.map((k) => [k.name, k.public_key, k.shown] as const))("is the one of the vectors for %s", async (_name, key, shown) => {
    expect(await deviceCode(key)).toBe(shown);
  });

  it("reads a key of the vectors with a leading zero in its code, or the padding is untested", () => {
    expect(vectors.keys.some((k) => k.code.startsWith("0"))).toBe(true);
  });
});
