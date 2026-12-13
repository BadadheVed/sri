// The ?next= value on /sign-in says where to go after signing in. It comes
// from the address bar, so anyone can put anything in it; following it blindly
// would turn the sign-in page into an open redirect. This accepts only a path
// inside this app and returns null for everything else.

const MAX_LENGTH = 512;

// Control characters anywhere are refused, not just newlines: browsers drop
// tabs and line breaks while parsing a URL, so "/<tab>/evil.com" would
// otherwise turn into the protocol-relative "//evil.com".
const CONTROL_CHARACTERS = /[\u0000-\u001f\u007f]/;

// A throwaway origin to resolve against. If the result lands anywhere else,
// the browser would leave this app however the string looks.
const PROBE_ORIGIN = "http://sage.invalid";

export function safeNext(raw: string | null | undefined): string | null {
  if (typeof raw !== "string" || raw.length === 0 || raw.length > MAX_LENGTH) return null;
  if (!raw.startsWith("/") || raw.startsWith("//")) return null;
  if (raw.includes("\\") || raw.includes("://")) return null;
  if (CONTROL_CHARACTERS.test(raw)) return null;

  try {
    if (new URL(raw, PROBE_ORIGIN).origin !== PROBE_ORIGIN) return null;
  } catch {
    return null;
  }
  return raw;
}
