// The six-digit code that this browser shows while it waits to be allowed.
// The person types it in the Straza app on a phone, which works it out from
// the fingerprint of the same key. strazad never sends a code, so this
// function and the app's are its only sources, both held to
// pkg/api/testdata/approver-device-v1.json.

// deviceCode answers the code of a public key, given as the standard base64
// of its SubjectPublicKeyInfo DER, which is what the enrollment sends: the
// first 4 bytes of the SHA-256 of the DER as an unsigned big endian number,
// modulo 1000000, as two groups of three digits.
export async function deviceCode(publicKeyB64: string): Promise<string> {
  const der = Uint8Array.from(atob(publicKeyB64), (c) => c.charCodeAt(0));
  const sum = new DataView(await crypto.subtle.digest("SHA-256", der));
  const six = String(sum.getUint32(0) % 1000000).padStart(6, "0");
  return six.slice(0, 3) + " " + six.slice(3);
}
