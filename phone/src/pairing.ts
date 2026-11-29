// Pairing is how the phone learns its credential: the desktop shows a link,
// the phone reads it, and the code it carries is the whole credential — the
// same bytes the daemon's Go side parses, so a link one side wrote the other
// side always reads.

export interface PairingPayload {
  deviceName: string;
  code: string;
}

// ParsePairingURI reads one flotilla://pair/v1 link. A link this build cannot
// parse is an error, never a guess: a wrong-shaped payload must not be read as
// a code.
export function parsePairingURI(uri: string): PairingPayload | null {
  const prefix = "flotilla://pair/v1?d=";
  if (!uri.startsWith(prefix)) {
    return null;
  }
  let body: unknown;
  try {
    body = JSON.parse(base64UrlDecode(uri.slice(prefix.length)));
  } catch {
    return null;
  }
  if (typeof body !== "object" || body === null) {
    return null;
  }
  const row = body as Record<string, unknown>;
  if (row.v !== "1" || typeof row.code !== "string" || row.code === "") {
    return null;
  }
  return {
    deviceName: typeof row.name === "string" ? row.name : "",
    code: row.code,
  };
}

function base64UrlDecode(encoded: string): string {
  const normalized = encoded.replace(/-/g, "+").replace(/_/g, "/");
  const padded = normalized + "=".repeat((4 - (normalized.length % 4)) % 4);
  const raw = atob(padded);
  const bytes = Uint8Array.from(raw, (c) => c.charCodeAt(0));
  return new TextDecoder().decode(bytes);
}

// groupedCode spells a code the way a person compares it: groups of four
// characters, so a screen can be checked against a camera capture.
export function groupedCode(code: string): string {
  const groups: string[] = [];
  for (let i = 0; i < code.length; i += 4) {
    groups.push(code.slice(i, i + 4));
  }
  return groups.join(" ");
}
