import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { type Enrollment, addRecord, clearRecord, patchRecord, readRecord } from "./idb";

// jsdom has no IndexedDB, so the store is a map that answers as the browser
// does: add of a key that is there fails its request with ConstraintError and
// ends the transaction, and every other call succeeds.
const rows = new Map<string, unknown>();
let broken: DOMException | null = null;
type Fake = Record<string, unknown> & { error?: unknown; result?: unknown };
const fire = (o: Fake, name: string) => (o[name] as (() => void) | undefined)?.();

function transaction() {
  const tx: Fake = {};
  const run = (act: () => unknown) => {
    const req: Fake = {};
    queueMicrotask(() => {
      try {
        if (broken) throw broken;
        req.result = act();
      } catch (e) {
        req.error = tx.error = e;
        fire(req, "onerror");
        fire(tx, "onerror");
        queueMicrotask(() => fire(tx, "onabort"));
        return;
      }
      fire(req, "onsuccess");
      queueMicrotask(() => fire(tx, "oncomplete"));
    });
    return req;
  };
  tx.objectStore = () => ({
    get: (key: string) => run(() => rows.get(key)),
    put: (v: unknown, key: string) => run(() => { rows.set(key, v); }),
    add: (v: unknown, key: string) => run(() => {
      if (rows.has(key)) throw new DOMException("Key already exists in the object store.", "ConstraintError");
      rows.set(key, v);
    }),
    clear: () => run(() => rows.clear()),
  });
  return tx;
}

beforeEach(() => {
  rows.clear();
  broken = null;
  vi.stubGlobal("indexedDB", {
    open: () => {
      const req: Fake = { result: { transaction, close: () => undefined } };
      queueMicrotask(() => fire(req, "onsuccess"));
      return req;
    },
  });
});
afterEach(() => vi.unstubAllGlobals());

const rec = (deviceId: string) => ({ deviceId, deviceToken: "dt-" + deviceId }) as Enrollment;

describe("the one record of this browser", () => {
  it("is added when none stands", async () => {
    expect(await addRecord(rec("apd_01"))).toBe(true);
    expect(await readRecord()).toEqual(rec("apd_01"));
  });

  it("is not overwritten by another, not even by one that starts at the same moment", async () => {
    expect((await Promise.all([addRecord(rec("apd_01")), addRecord(rec("apd_02"))])).sort()).toEqual([false, true]);
    expect(await readRecord()).toEqual(rec("apd_01"));
    expect(await addRecord(rec("apd_03"))).toBe(false);
    expect(await readRecord()).toEqual(rec("apd_01"));
  });

  it("is added again once it was removed", async () => {
    await addRecord(rec("apd_01"));
    await clearRecord();
    expect(await addRecord(rec("apd_02"))).toBe(true);
  });

  it("fails with the browser's reason when the write fails for another one", async () => {
    broken = new DOMException("The quota is exhausted.", "QuotaExceededError");
    await expect(addRecord(rec("apd_01"))).rejects.toThrow("The quota is exhausted.");
  });

  it("still takes a renewed token", async () => {
    await addRecord(rec("apd_01"));
    await patchRecord({ deviceToken: "dt-2" });
    expect((await readRecord())?.deviceToken).toBe("dt-2");
  });
});
