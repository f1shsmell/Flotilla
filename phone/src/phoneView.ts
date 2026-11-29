// Pure projections of the phone's slice of the fleet. The daemon's phone-role
// table decides what may be asked; these decide what the three entries show.

export type Lifecycle = "working" | "blocked" | "done" | "idle" | "unknown";

export interface PhoneSession {
  id: string;
  mode: string;
  command: string;
  dir: string;
  lifecycle: Lifecycle;
  reachable: boolean;
}

// attentionRank orders the phone's fleet exactly like the desktop's: what
// needs the user sits highest, across every entry.
function attentionRank(lifecycle: Lifecycle): number {
  switch (lifecycle) {
    case "blocked":
      return 0;
    case "done":
      return 1;
    case "unknown":
      return 2;
    case "working":
      return 3;
    default:
      return 4;
  }
}

export function orderSessions(sessions: PhoneSession[]): PhoneSession[] {
  return [...sessions].sort(
    (a, b) => attentionRank(a.lifecycle) - attentionRank(b.lifecycle),
  );
}

// parsePhoneSessions reads a daemon.status answer the phone-role gate allows.
// A field this build cannot name drops the row rather than guessing: a phone
// that invented a session would offer a tap that goes nowhere.
export function parsePhoneSessions(raw: unknown): PhoneSession[] {
  // The tunnel answers daemon.status, whose fleet sits under "sessions"; a
  // bare array is accepted too, because a caller may have unwrapped it.
  const rows = Array.isArray(raw) ? raw : (raw as { sessions?: unknown } | null)?.sessions;
  if (!Array.isArray(rows)) {
    return [];
  }
  const out: PhoneSession[] = [];
  for (const entry of rows) {
    const row = (entry ?? {}) as Record<string, unknown>;
    if (typeof row.id !== "string" || row.id === "") {
      continue;
    }
    out.push({
      id: row.id,
      mode: typeof row.mode === "string" && row.mode !== "" ? row.mode : "pty",
      command: typeof row.command === "string" ? row.command : "",
      dir: typeof row.dir === "string" ? row.dir : "",
      lifecycle: asLifecycle(row.state),
      reachable: row.reachable === true,
    });
  }
  return orderSessions(out);
}

const lifecycles: readonly Lifecycle[] = ["working", "blocked", "done", "idle", "unknown"];

function asLifecycle(value: unknown): Lifecycle {
  return typeof value === "string" && (lifecycles as readonly string[]).includes(value)
    ? (value as Lifecycle)
    : "unknown";
}

// PhoneEntry is the three-entry IA the design spells: the fleet, what waits
// on the phone, and where dispatch happens. The bottom bar names the three.
export type PhoneEntry = "fleet" | "inbox" | "dispatch";

// inboxEntry is what the fleet's inbox projects for a phone: a session that
// waits on the phone, with the question it asked when it asked one.
export interface InboxEntry {
  id: string;
  // kind is the daemon's own: input wanted, or a finished turn unread.
  kind: string;
  question: string;
}

export function parseInbox(raw: unknown): InboxEntry[] {
  if (!Array.isArray(raw)) {
    return [];
  }
  const out: InboxEntry[] = [];
  for (const item of raw) {
    const row = (item ?? {}) as Record<string, unknown>;
    if (typeof row.id !== "string" || row.id === "" || typeof row.kind !== "string") {
      continue;
    }
    out.push({
      id: row.id,
      kind: row.kind,
      question: typeof row.question === "string" ? row.question : "",
    });
  }
  return out;
}

// dispatchTargets are the workspaces a phone may dispatch into: the
// directories the fleet already serves. A phone cannot register a new
// project — that is desktop's decision, enforced by the daemon's own table.
export function dispatchTargets(sessions: PhoneSession[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const session of sessions) {
    if (session.dir !== "" && !seen.has(session.dir)) {
      seen.add(session.dir);
      out.push(session.dir);
    }
  }
  return out.sort();
}
